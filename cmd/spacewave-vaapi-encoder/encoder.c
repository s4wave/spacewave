#define _GNU_SOURCE
#include "encoder.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#include <drm/drm_fourcc.h>
#include <va/va.h>
#include <va/va_drmcommon.h>

#include <libavcodec/avcodec.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersink.h>
#include <libavfilter/buffersrc.h>
#include <libavutil/avutil.h>
#include <libavutil/hwcontext.h>
#include <libavutil/hwcontext_drm.h>
#include <libavutil/hwcontext_vaapi.h>
#include <libavutil/opt.h>
#include <libavutil/pixfmt.h>

struct VaapiEncoder {
    AVBufferRef *drm_dev_ctx;
    AVBufferRef *va_dev_ctx;

    // Currently mapped DMA-BUF scanout.
    int dmabuf_fds[4];
    int dmabuf_num_planes;
    AVDRMFrameDescriptor drm_desc;
    AVBufferRef *drm_frames_ctx;
    AVBufferRef *in_va_frames_ctx;
    AVFrame *drm_frame;
    AVFrame *va_frame;

    // Active geometry and rate-control configuration.
    uint32_t width;
    uint32_t height;
    uint32_t backing_w;
    uint32_t backing_h;
    uint32_t fourcc;
    int y0_top;
    uint32_t bitrate_kbps;

    // GPU VPP filter graph: VAAPI BGR0 -> [vflip] -> VAAPI NV12.
    AVFilterGraph *graph;
    AVFilterContext *buffersrc_ctx;
    AVFilterContext *buffersink_ctx;

    // Hardware H.264 VA-API encoder context and reusable frame/packet.
    AVCodecContext *codec_ctx;
    AVFrame *vpp_out_frame;
    AVPacket *pkt;
    int64_t pts;
    int64_t last_reopen_us;
};

static int64_t monotonic_us(void);

static void noop_buffer_free(void *opaque, uint8_t *data) {
    (void)opaque;
    (void)data;
}

static void set_err(char *errbuf, size_t errlen, const char *prefix, int av_err) {
    if (!errbuf || errlen == 0) {
        return;
    }
    if (av_err < 0) {
        char avmsg[128];
        av_strerror(av_err, avmsg, sizeof(avmsg));
        snprintf(errbuf, errlen, "%s: %s", prefix, avmsg);
    } else {
        snprintf(errbuf, errlen, "%s", prefix);
    }
}

static enum AVPixelFormat fourcc_to_sw_pixfmt(uint32_t fourcc) {
    switch (fourcc) {
    case DRM_FORMAT_XRGB8888:
        return AV_PIX_FMT_BGR0;
    case DRM_FORMAT_ARGB8888:
        return AV_PIX_FMT_BGRA;
    case DRM_FORMAT_XBGR8888:
        return AV_PIX_FMT_RGB0;
    case DRM_FORMAT_ABGR8888:
        return AV_PIX_FMT_RGBA;
    case DRM_FORMAT_NV12:
        return AV_PIX_FMT_NV12;
    default:
        return AV_PIX_FMT_BGR0;
    }
}

static void release_dmabuf_frames(VaapiEncoder *enc) {
    if (enc->va_frame) {
        av_frame_free(&enc->va_frame);
    }
    if (enc->drm_frame) {
        av_frame_free(&enc->drm_frame);
    }
    for (int i = 0; i < 4; i++) {
        if (enc->dmabuf_fds[i] >= 0) {
            close(enc->dmabuf_fds[i]);
            enc->dmabuf_fds[i] = -1;
        }
    }
    enc->dmabuf_num_planes = 0;
}

static void release_dmabuf_surface(VaapiEncoder *enc) {
    release_dmabuf_frames(enc);
    if (enc->in_va_frames_ctx) {
        av_buffer_unref(&enc->in_va_frames_ctx);
    }
    if (enc->drm_frames_ctx) {
        av_buffer_unref(&enc->drm_frames_ctx);
    }
}

static void release_pipeline(VaapiEncoder *enc) {
    if (enc->codec_ctx) {
        avcodec_free_context(&enc->codec_ctx);
    }
    if (enc->graph) {
        avfilter_graph_free(&enc->graph);
        enc->buffersrc_ctx = NULL;
        enc->buffersink_ctx = NULL;
    }
}

static int open_codec(VaapiEncoder *enc, uint32_t bitrate_kbps, char *errbuf, size_t errlen) {
    if (enc->codec_ctx) {
        avcodec_free_context(&enc->codec_ctx);
    }
    if (bitrate_kbps < 500) {
        bitrate_kbps = 8000;
    }

    const AVCodec *codec = avcodec_find_encoder_by_name("h264_vaapi");
    if (!codec) {
        set_err(errbuf, errlen, "h264_vaapi encoder not found", 0);
        return -1;
    }

    AVCodecContext *ctx = avcodec_alloc_context3(codec);
    if (!ctx) {
        set_err(errbuf, errlen, "alloc h264_vaapi context", 0);
        return -1;
    }

    AVBufferRef *sink_frames = av_buffersink_get_hw_frames_ctx(enc->buffersink_ctx);
    if (!sink_frames) {
        avcodec_free_context(&ctx);
        set_err(errbuf, errlen, "buffersink missing hw_frames_ctx", 0);
        return -1;
    }

    ctx->width = (int)enc->width;
    ctx->height = (int)enc->height;
    ctx->pix_fmt = AV_PIX_FMT_VAAPI;
    ctx->time_base = (AVRational){1, 60};
    ctx->framerate = (AVRational){60, 1};
    ctx->gop_size = 36000; // On-demand IDR only (no periodic 1.0 s GOP stalls).
    ctx->max_b_frames = 0;
    ctx->bit_rate = (int64_t)bitrate_kbps * 1000;
    ctx->rc_max_rate = ctx->bit_rate;
    ctx->rc_buffer_size = (int)(ctx->bit_rate / 15);
    ctx->hw_frames_ctx = av_buffer_ref(sink_frames);
    if (!ctx->hw_frames_ctx) {
        avcodec_free_context(&ctx);
        set_err(errbuf, errlen, "ref sink hw_frames_ctx", 0);
        return -1;
    }

    av_opt_set(ctx->priv_data, "rc_mode", "CBR", 0);
    av_opt_set_int(ctx->priv_data, "async_depth", 1, 0);
    av_opt_set_int(ctx->priv_data, "idr_interval", 0, 0);
    av_opt_set_int(ctx->priv_data, "aud", 0, 0);
    av_opt_set(ctx->priv_data, "profile", "constrained_baseline", 0);

    int ret = avcodec_open2(ctx, codec, NULL);
    if (ret < 0) {
        // Retry with main profile if driver rejects constrained_baseline for 1440p.
        av_opt_set(ctx->priv_data, "profile", "main", 0);
        ret = avcodec_open2(ctx, codec, NULL);
    }
    if (ret < 0) {
        avcodec_free_context(&ctx);
        set_err(errbuf, errlen, "avcodec_open2(h264_vaapi)", ret);
        return -1;
    }

    enc->codec_ctx = ctx;
    enc->bitrate_kbps = bitrate_kbps;
    return 0;
}

static int rebuild_pipeline(VaapiEncoder *enc, uint32_t bitrate_kbps, char *errbuf, size_t errlen) {
    release_pipeline(enc);

    AVFilterGraph *graph = avfilter_graph_alloc();
    if (!graph) {
        set_err(errbuf, errlen, "alloc filter graph", 0);
        return -1;
    }

    const AVFilter *buffersrc = avfilter_get_by_name("buffer");
    const AVFilter *buffersink = avfilter_get_by_name("buffersink");
    if (!buffersrc || !buffersink) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "buffer/buffersink filters missing", 0);
        return -1;
    }

    AVFilterContext *src_ctx = avfilter_graph_alloc_filter(graph, buffersrc, "in");
    if (!src_ctx) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "alloc buffersrc", 0);
        return -1;
    }

    AVBufferSrcParameters *par = av_buffersrc_parameters_alloc();
    if (!par) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "alloc buffersrc params", 0);
        return -1;
    }
    par->format = AV_PIX_FMT_VAAPI;
    par->width = (int)enc->backing_w;
    par->height = (int)enc->backing_h;
    par->time_base = (AVRational){1, 60};
    par->sample_aspect_ratio = (AVRational){1, 1};
    par->hw_frames_ctx = enc->in_va_frames_ctx;
    int ret = av_buffersrc_parameters_set(src_ctx, par);
    av_free(par);
    if (ret < 0) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "set buffersrc hw_frames_ctx", ret);
        return -1;
    }
    ret = avfilter_init_str(src_ctx, NULL);
    if (ret < 0) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "init buffersrc", ret);
        return -1;
    }

    AVFilterContext *sink_ctx = NULL;
    ret = avfilter_graph_create_filter(&sink_ctx, buffersink, "out", NULL, NULL, graph);
    if (ret < 0) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "create buffersink", ret);
        return -1;
    }

    char filter_desc[256];
    // QEMU virtio-gpu-gl-pci sets y0_top=0 for VirGL scanouts whose VA-API
    // DMA-BUF row 0 is already top-down; flip vertically only when y0_top!=0.
    if (enc->y0_top) {
        snprintf(filter_desc, sizeof(filter_desc),
                 "transpose_vaapi=dir=vflip,scale_vaapi=w=%u:h=%u:format=nv12:mode=fast",
                 enc->width, enc->height);
    } else {
        snprintf(filter_desc, sizeof(filter_desc),
                 "scale_vaapi=w=%u:h=%u:format=nv12:mode=fast",
                 enc->width, enc->height);
    }

    AVFilterInOut *outputs = avfilter_inout_alloc();
    AVFilterInOut *inputs = avfilter_inout_alloc();
    if (!outputs || !inputs) {
        avfilter_inout_free(&outputs);
        avfilter_inout_free(&inputs);
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "alloc filter inout", 0);
        return -1;
    }
    outputs->name = av_strdup("in");
    outputs->filter_ctx = src_ctx;
    outputs->pad_idx = 0;
    outputs->next = NULL;

    inputs->name = av_strdup("out");
    inputs->filter_ctx = sink_ctx;
    inputs->pad_idx = 0;
    inputs->next = NULL;

    ret = avfilter_graph_parse_ptr(graph, filter_desc, &inputs, &outputs, NULL);
    avfilter_inout_free(&outputs);
    avfilter_inout_free(&inputs);
    if (ret < 0) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "parse vaapi filter graph", ret);
        return -1;
    }

    for (unsigned i = 0; i < graph->nb_filters; i++) {
        graph->filters[i]->hw_device_ctx = av_buffer_ref(enc->va_dev_ctx);
    }

    ret = avfilter_graph_config(graph, NULL);
    if (ret < 0) {
        avfilter_graph_free(&graph);
        set_err(errbuf, errlen, "config vaapi filter graph", ret);
        return -1;
    }

    enc->graph = graph;
    enc->buffersrc_ctx = src_ctx;
    enc->buffersink_ctx = sink_ctx;

    return open_codec(enc, bitrate_kbps, errbuf, errlen);
}

VaapiEncoder *vaapi_encoder_open(const char *render_node, char *errbuf, size_t errlen) {
    av_log_set_level(AV_LOG_ERROR);

    VaapiEncoder *enc = calloc(1, sizeof(*enc));
    if (!enc) {
        set_err(errbuf, errlen, "calloc VaapiEncoder", 0);
        return NULL;
    }
    for (int i = 0; i < 4; i++) {
        enc->dmabuf_fds[i] = -1;
    }

    const char *node = (render_node && render_node[0]) ? render_node : "/dev/dri/renderD128";
    int ret = av_hwdevice_ctx_create(&enc->drm_dev_ctx, AV_HWDEVICE_TYPE_DRM, node, NULL, 0);
    if (ret < 0) {
        set_err(errbuf, errlen, "av_hwdevice_ctx_create(DRM)", ret);
        free(enc);
        return NULL;
    }
    ret = av_hwdevice_ctx_create_derived(&enc->va_dev_ctx, AV_HWDEVICE_TYPE_VAAPI, enc->drm_dev_ctx, 0);
    if (ret < 0) {
        set_err(errbuf, errlen, "av_hwdevice_ctx_create_derived(VAAPI)", ret);
        av_buffer_unref(&enc->drm_dev_ctx);
        free(enc);
        return NULL;
    }

    enc->vpp_out_frame = av_frame_alloc();
    enc->pkt = av_packet_alloc();
    if (!enc->vpp_out_frame || !enc->pkt) {
        set_err(errbuf, errlen, "alloc frame/packet", 0);
        vaapi_encoder_close(enc);
        return NULL;
    }
    return enc;
}

int vaapi_encoder_set_dmabuf(
    VaapiEncoder *enc,
    const int *fds,
    int num_planes,
    uint32_t width,
    uint32_t height,
    uint32_t backing_w,
    uint32_t backing_h,
    uint32_t fourcc,
    uint64_t modifier,
    const uint32_t *offsets,
    const uint32_t *strides,
    int y0_top,
    uint32_t bitrate_kbps,
    char *errbuf,
    size_t errlen) {
    if (!enc || !fds || num_planes < 1 || num_planes > 4 || width == 0 || height == 0) {
        set_err(errbuf, errlen, "invalid dmabuf parameters", 0);
        return -1;
    }
    if (backing_w == 0) {
        backing_w = width;
    }
    if (backing_h == 0) {
        backing_h = height;
    }

    int need_rebuild = (enc->graph == NULL) ||
                       (enc->codec_ctx == NULL) ||
                       (enc->drm_frames_ctx == NULL) ||
                       (enc->in_va_frames_ctx == NULL) ||
                       (enc->width != width) ||
                       (enc->height != height) ||
                       (enc->backing_w != backing_w) ||
                       (enc->backing_h != backing_h) ||
                       (enc->fourcc != fourcc) ||
                       (enc->y0_top != y0_top);

    if (need_rebuild) {
        release_dmabuf_surface(enc);
    } else {
        release_dmabuf_frames(enc);
    }

    // Dup every incoming DMA-BUF fd so this surface owns its lifetime cleanly.
    for (int i = 0; i < num_planes; i++) {
        enc->dmabuf_fds[i] = fcntl(fds[i], F_DUPFD_CLOEXEC, 0);
        if (enc->dmabuf_fds[i] < 0) {
            release_dmabuf_frames(enc);
            set_err(errbuf, errlen, "dup dmabuf fd", 0);
            return -1;
        }
    }
    enc->dmabuf_num_planes = num_planes;

    // Build AVDRMFrameDescriptor describing QEMU's ScanoutDMABUF planes.
    memset(&enc->drm_desc, 0, sizeof(enc->drm_desc));
    enc->drm_desc.nb_objects = num_planes;
    for (int i = 0; i < num_planes; i++) {
        enc->drm_desc.objects[i].fd = enc->dmabuf_fds[i];
        enc->drm_desc.objects[i].size = (size_t)strides[i] * (size_t)backing_h;
        enc->drm_desc.objects[i].format_modifier = modifier;
    }
    enc->drm_desc.nb_layers = 1;
    enc->drm_desc.layers[0].format = fourcc;
    enc->drm_desc.layers[0].nb_planes = num_planes;
    for (int i = 0; i < num_planes; i++) {
        enc->drm_desc.layers[0].planes[i].object_index = i;
        enc->drm_desc.layers[0].planes[i].offset = offsets[i];
        enc->drm_desc.layers[0].planes[i].pitch = strides[i];
    }

    int ret = 0;
    if (need_rebuild) {
        // Create a DRM hw_frames_ctx and derive a VA-API frames context from it so
        // av_hwframe_map maps the DMA-BUF fds via VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2.
        enc->drm_frames_ctx = av_hwframe_ctx_alloc(enc->drm_dev_ctx);
        if (!enc->drm_frames_ctx) {
            release_dmabuf_surface(enc);
            set_err(errbuf, errlen, "alloc input drm hw_frames_ctx", 0);
            return -1;
        }
        AVHWFramesContext *dctx = (AVHWFramesContext *)enc->drm_frames_ctx->data;
        dctx->format = AV_PIX_FMT_DRM_PRIME;
        dctx->sw_format = fourcc_to_sw_pixfmt(fourcc);
        dctx->width = (int)backing_w;
        dctx->height = (int)backing_h;
        ret = av_hwframe_ctx_init(enc->drm_frames_ctx);
        if (ret < 0) {
            release_dmabuf_surface(enc);
            set_err(errbuf, errlen, "init input drm hw_frames_ctx", ret);
            return -1;
        }

        ret = av_hwframe_ctx_create_derived(
            &enc->in_va_frames_ctx, AV_PIX_FMT_VAAPI, enc->va_dev_ctx, enc->drm_frames_ctx, 0);
        if (ret < 0) {
            release_dmabuf_surface(enc);
            set_err(errbuf, errlen, "derive input vaapi hw_frames_ctx", ret);
            return -1;
        }
    }

    enc->drm_frame = av_frame_alloc();
    enc->va_frame = av_frame_alloc();
    if (!enc->drm_frame || !enc->va_frame) {
        release_dmabuf_frames(enc);
        set_err(errbuf, errlen, "alloc drm/va frames", 0);
        return -1;
    }
    enc->drm_frame->format = AV_PIX_FMT_DRM_PRIME;
    enc->drm_frame->width = (int)backing_w;
    enc->drm_frame->height = (int)backing_h;
    enc->drm_frame->hw_frames_ctx = av_buffer_ref(enc->drm_frames_ctx);
    enc->drm_frame->data[0] = (uint8_t *)&enc->drm_desc;
    enc->drm_frame->buf[0] = av_buffer_create(
        (uint8_t *)&enc->drm_desc, sizeof(enc->drm_desc), noop_buffer_free, NULL, 0);

    enc->va_frame->format = AV_PIX_FMT_VAAPI;
    enc->va_frame->hw_frames_ctx = av_buffer_ref(enc->in_va_frames_ctx);
    ret = av_hwframe_map(enc->va_frame, enc->drm_frame, AV_HWFRAME_MAP_READ);
    if (ret < 0) {
        release_dmabuf_frames(enc);
        set_err(errbuf, errlen, "av_hwframe_map(DRM_PRIME->VAAPI)", ret);
        return -1;
    }
    enc->va_frame->width = (int)backing_w;
    enc->va_frame->height = (int)backing_h;

    enc->width = width;
    enc->height = height;
    enc->backing_w = backing_w;
    enc->backing_h = backing_h;
    enc->fourcc = fourcc;
    enc->y0_top = y0_top;

    if (!need_rebuild) {
        return 0;
    }
    return rebuild_pipeline(enc, bitrate_kbps ? bitrate_kbps : enc->bitrate_kbps, errbuf, errlen);
}

int vaapi_encoder_encode_current(
    VaapiEncoder *enc,
    int force_idr,
    uint32_t bitrate_kbps,
    const uint8_t **out_data,
    size_t *out_len,
    int *out_is_keyframe,
    char *errbuf,
    size_t errlen) {
    if (!enc || !enc->va_frame || !enc->codec_ctx || !enc->buffersrc_ctx || !enc->buffersink_ctx) {
        set_err(errbuf, errlen, "vaapi encoder has no active dmabuf scanout", 0);
        return -1;
    }

    // Update bitrate smoothly in place for routine FramePacer adjustments so
    // congestion backoff never stalls the encoder or triggers a 250 KiB IDR.
    // Only reopen the codec on severe (>= 50%) shifts at most once every 5 s.
    if (bitrate_kbps >= 500 && enc->bitrate_kbps > 0 && bitrate_kbps != enc->bitrate_kbps) {
        int64_t diff = (int64_t)bitrate_kbps - (int64_t)enc->bitrate_kbps;
        if (diff < 0) {
            diff = -diff;
        }
        int64_t now_us = monotonic_us();
        if (diff * 2 >= (int64_t)enc->bitrate_kbps &&
            (enc->last_reopen_us == 0 || (now_us - enc->last_reopen_us) >= 5000000LL)) {
            if (open_codec(enc, bitrate_kbps, errbuf, errlen) < 0) {
                return -1;
            }
            enc->last_reopen_us = now_us;
            force_idr = 1;
        } else {
            enc->bitrate_kbps = bitrate_kbps;
            enc->codec_ctx->bit_rate = (int64_t)bitrate_kbps * 1000LL;
            enc->codec_ctx->rc_max_rate = enc->codec_ctx->bit_rate;
        }
    }

    // Push a lightweight reference to the zero-copy VA-API scanout into VPP.
    AVFrame *ref = av_frame_alloc();
    if (!ref) {
        set_err(errbuf, errlen, "alloc input ref frame", 0);
        return -1;
    }
    int ret = av_frame_ref(ref, enc->va_frame);
    if (ret < 0) {
        av_frame_free(&ref);
        set_err(errbuf, errlen, "ref input va_frame", ret);
        return -1;
    }
    ref->pts = enc->pts++;

    ret = av_buffersrc_add_frame_flags(enc->buffersrc_ctx, ref, AV_BUFFERSRC_FLAG_KEEP_REF);
    av_frame_free(&ref);
    if (ret < 0) {
        set_err(errbuf, errlen, "buffersrc_add_frame", ret);
        return -1;
    }

    av_frame_unref(enc->vpp_out_frame);
    ret = av_buffersink_get_frame(enc->buffersink_ctx, enc->vpp_out_frame);
    if (ret < 0) {
        set_err(errbuf, errlen, "buffersink_get_frame", ret);
        return -1;
    }

    enc->vpp_out_frame->pict_type = force_idr ? AV_PICTURE_TYPE_I : AV_PICTURE_TYPE_NONE;
    if (force_idr) {
        enc->vpp_out_frame->flags |= AV_FRAME_FLAG_KEY;
    } else {
        enc->vpp_out_frame->flags &= ~AV_FRAME_FLAG_KEY;
    }
    ret = avcodec_send_frame(enc->codec_ctx, enc->vpp_out_frame);
    if (ret < 0) {
        av_frame_unref(enc->vpp_out_frame);
        set_err(errbuf, errlen, "avcodec_send_frame", ret);
        return -1;
    }

    av_packet_unref(enc->pkt);
    ret = avcodec_receive_packet(enc->codec_ctx, enc->pkt);
    if (ret < 0) {
        av_frame_unref(enc->vpp_out_frame);
        set_err(errbuf, errlen, "avcodec_receive_packet", ret);
        return -1;
    }

    // Guarantee on-demand IDR recovery: if the VA-API driver emitted a non-IDR
    // frame despite AV_PICTURE_TYPE_I + AV_FRAME_FLAG_KEY, reopen h264_vaapi
    // and re-encode the already-filtered NV12 surface so SPS+PPS+IDR is emitted.
    if (force_idr && !(enc->pkt->flags & AV_PKT_FLAG_KEY)) {
        if (open_codec(enc, enc->bitrate_kbps, errbuf, errlen) < 0) {
            av_frame_unref(enc->vpp_out_frame);
            return -1;
        }
        enc->vpp_out_frame->pict_type = AV_PICTURE_TYPE_I;
        enc->vpp_out_frame->flags |= AV_FRAME_FLAG_KEY;
        ret = avcodec_send_frame(enc->codec_ctx, enc->vpp_out_frame);
        if (ret < 0) {
            av_frame_unref(enc->vpp_out_frame);
            set_err(errbuf, errlen, "avcodec_send_frame (forced idr)", ret);
            return -1;
        }
        av_packet_unref(enc->pkt);
        ret = avcodec_receive_packet(enc->codec_ctx, enc->pkt);
        if (ret < 0) {
            av_frame_unref(enc->vpp_out_frame);
            set_err(errbuf, errlen, "avcodec_receive_packet (forced idr)", ret);
            return -1;
        }
    }
    av_frame_unref(enc->vpp_out_frame);

    *out_data = enc->pkt->data;
    *out_len = (size_t)enc->pkt->size;
    *out_is_keyframe = (enc->pkt->flags & AV_PKT_FLAG_KEY) != 0;
    return 0;
}

static int64_t monotonic_us(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000000LL + ts.tv_nsec / 1000LL;
}

int vaapi_encoder_bench(
    VaapiEncoder *enc,
    uint32_t width,
    uint32_t height,
    int n_frames,
    int64_t *out_us,
    char *errbuf,
    size_t errlen) {
    if (!enc || n_frames <= 0) {
        set_err(errbuf, errlen, "invalid bench args", 0);
        return -1;
    }

    // Allocate a real GPU BGR0 VA-API surface and export it as DRM_PRIME_2
    // so the benchmark exercises the exact zero-copy ScanoutDMABUF2 import path.
    AVHWDeviceContext *dev_ctx = (AVHWDeviceContext *)enc->va_dev_ctx->data;
    AVVAAPIDeviceContext *va_ctx = (AVVAAPIDeviceContext *)dev_ctx->hwctx;

    VASurfaceAttrib attrib;
    memset(&attrib, 0, sizeof(attrib));
    attrib.type = VASurfaceAttribPixelFormat;
    attrib.flags = VA_SURFACE_ATTRIB_SETTABLE;
    attrib.value.type = VAGenericValueTypeInteger;
    attrib.value.value.i = VA_FOURCC_BGRX;

    VASurfaceID surf = VA_INVALID_ID;
    VAStatus st = vaCreateSurfaces(va_ctx->display, VA_RT_FORMAT_RGB32, width, height, &surf, 1, &attrib, 1);
    if (st != VA_STATUS_SUCCESS) {
        set_err(errbuf, errlen, "vaCreateSurfaces(BGRX) for bench", 0);
        return -1;
    }

    VADRMPRIMESurfaceDescriptor prime;
    memset(&prime, 0, sizeof(prime));
    st = vaExportSurfaceHandle(
        va_ctx->display,
        surf,
        VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2,
        VA_EXPORT_SURFACE_READ_ONLY | VA_EXPORT_SURFACE_SEPARATE_LAYERS,
        &prime);
    if (st != VA_STATUS_SUCCESS) {
        vaDestroySurfaces(va_ctx->display, &surf, 1);
        set_err(errbuf, errlen, "vaExportSurfaceHandle(DRM_PRIME_2)", 0);
        return -1;
    }

    int fds[4] = {-1, -1, -1, -1};
    uint32_t offsets[4] = {0, 0, 0, 0};
    uint32_t strides[4] = {0, 0, 0, 0};
    int nplanes = (int)prime.layers[0].num_planes;
    if (nplanes > 4) {
        nplanes = 4;
    }
    for (int i = 0; i < nplanes; i++) {
        uint32_t obj = prime.layers[0].object_index[i];
        fds[i] = prime.objects[obj].fd;
        offsets[i] = prime.layers[0].offset[i];
        strides[i] = prime.layers[0].pitch[i];
    }

    int rc = vaapi_encoder_set_dmabuf(
        enc, fds, nplanes, width, height, width, height,
        prime.layers[0].drm_format, prime.objects[0].drm_format_modifier,
        offsets, strides, 1, 12000, errbuf, errlen);

    for (uint32_t i = 0; i < prime.num_objects; i++) {
        if (prime.objects[i].fd >= 0) {
            close(prime.objects[i].fd);
        }
    }

    if (rc < 0) {
        vaDestroySurfaces(va_ctx->display, &surf, 1);
        return -1;
    }

    for (int i = 0; i < n_frames; i++) {
        const uint8_t *data = NULL;
        size_t len = 0;
        int is_key = 0;
        int want_idr = (i == 0 || (n_frames >= 10 && i == n_frames / 2));
        int64_t t0 = monotonic_us();
        rc = vaapi_encoder_encode_current(enc, want_idr, 12000, &data, &len, &is_key, errbuf, errlen);
        int64_t t1 = monotonic_us();
        if (rc < 0) {
            vaDestroySurfaces(va_ctx->display, &surf, 1);
            return -1;
        }
        if (want_idr && !is_key) {
            vaDestroySurfaces(va_ctx->display, &surf, 1);
            set_err(errbuf, errlen, "forced IDR did not produce keyframe", 0);
            return -1;
        }
        out_us[i] = t1 - t0;
    }

    release_dmabuf_surface(enc);
    vaDestroySurfaces(va_ctx->display, &surf, 1);
    return 0;
}

void vaapi_encoder_close(VaapiEncoder *enc) {
    if (!enc) {
        return;
    }
    release_pipeline(enc);
    release_dmabuf_surface(enc);
    if (enc->vpp_out_frame) {
        av_frame_free(&enc->vpp_out_frame);
    }
    if (enc->pkt) {
        av_packet_free(&enc->pkt);
    }
    if (enc->va_dev_ctx) {
        av_buffer_unref(&enc->va_dev_ctx);
    }
    if (enc->drm_dev_ctx) {
        av_buffer_unref(&enc->drm_dev_ctx);
    }
    free(enc);
}
