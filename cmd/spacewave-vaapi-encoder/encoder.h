#ifndef SPACEWAVE_VAAPI_ENCODER_H
#define SPACEWAVE_VAAPI_ENCODER_H

#include <stddef.h>
#include <stdint.h>

typedef struct VaapiEncoder VaapiEncoder;

// vaapi_encoder_open opens the DRM/VA-API hardware device at render_node
// (e.g. "/dev/dri/renderD128").
VaapiEncoder *vaapi_encoder_open(const char *render_node, char *errbuf, size_t errlen);

// vaapi_encoder_set_dmabuf imports 1..4 DRM DMA-BUF fds as a zero-copy VA-API
// surface and prepares the GPU VPP (optional vflip + NV12 conversion) and
// h264_vaapi encoder for width x height. Ownership of fds is taken (duped or
// closed on teardown; caller may close its own fds after this call returns).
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
    size_t errlen);

// vaapi_encoder_encode_current runs GPU VPP + h264_vaapi on the currently bound
// zero-copy DMA-BUF scanout. *out_data points into enc's internal AVPacket
// buffer and stays valid until the next encode or close call.
int vaapi_encoder_encode_current(
    VaapiEncoder *enc,
    int force_idr,
    uint32_t bitrate_kbps,
    const uint8_t **out_data,
    size_t *out_len,
    int *out_is_keyframe,
    char *errbuf,
    size_t errlen);

// vaapi_encoder_bench runs a self-contained zero-copy DRM_PRIME -> VA-API
// h264_vaapi benchmark for n_frames of width x height and stores per-frame
// encode durations in microseconds into out_us (length n_frames).
int vaapi_encoder_bench(
    VaapiEncoder *enc,
    uint32_t width,
    uint32_t height,
    int n_frames,
    int64_t *out_us,
    char *errbuf,
    size_t errlen);

// vaapi_encoder_close releases all VA-API surfaces, filter graphs, and codec state.
void vaapi_encoder_close(VaapiEncoder *enc);

#endif
