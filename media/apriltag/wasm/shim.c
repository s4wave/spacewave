// shim.c exports one tag36h11 detector to a WASI host. The host copies a
// grayscale picture into memory from at_alloc, calls at_detect, and reads one
// record of AT_RECORD doubles for each detected tag. build.bash links it with
// the AprilTag library into apriltag.wasm.
#include <stdlib.h>
#include "apriltag.h"
#include "apriltag_pose.h"
#include "tag36h11.h"

#define AT_RECORD 26

static apriltag_detector_t *detector;
static apriltag_family_t *family;

__attribute__((export_name("at_alloc"))) void *at_alloc(size_t n) { return malloc(n); }
__attribute__((export_name("at_free"))) void at_free(void *p) { free(p); }

// at_init builds the tag36h11 detector. decimate trades range for speed.
__attribute__((export_name("at_init"))) int at_init(float decimate) {
    family = tag36h11_create();
    detector = apriltag_detector_create();
    if (!family || !detector) return -1;
    apriltag_detector_add_family(detector, family);
    detector->nthreads = 1;
    detector->quad_decimate = decimate;
    return 0;
}

// at_detect finds tags in the picture and estimates each pose from
// params = {tag size in meters, fx, fy, cx, cy}. It writes at most max records
// to out: id, hamming, decision margin, pose error, center[2], corners[8],
// rotation[9] row major, translation[3]. It returns the number of tags found.
__attribute__((export_name("at_detect"))) int at_detect(uint8_t *img, int w, int h, int stride, const double *params, double *out, int max) {
    image_u8_t im = {.width = w, .height = h, .stride = stride, .buf = img};
    zarray_t *dets = apriltag_detector_detect(detector, &im);
    int n = zarray_size(dets);
    for (int i = 0; i < n && i < max; i++) {
        apriltag_detection_t *det;
        zarray_get(dets, i, &det);
        apriltag_detection_info_t info = {.det = det, .tagsize = params[0], .fx = params[1], .fy = params[2], .cx = params[3], .cy = params[4]};
        apriltag_pose_t pose;
        double err = estimate_tag_pose(&info, &pose);
        double *r = out + i * AT_RECORD;
        r[0] = det->id; r[1] = det->hamming; r[2] = det->decision_margin; r[3] = err;
        r[4] = det->c[0]; r[5] = det->c[1];
        for (int j = 0; j < 4; j++) { r[6 + 2 * j] = det->p[j][0]; r[7 + 2 * j] = det->p[j][1]; }
        for (int j = 0; j < 9; j++) r[14 + j] = pose.R->data[j];
        for (int j = 0; j < 3; j++) r[23 + j] = pose.t->data[j];
        matd_destroy(pose.R);
        matd_destroy(pose.t);
    }
    apriltag_detections_destroy(dets);
    return n;
}

// at_render writes the tag's 10x10 cell picture, 0 for black and 255 for white,
// including its white outer ring, to out. It returns -1 for an unknown id.
__attribute__((export_name("at_render"))) int at_render(int id, uint8_t *out) {
    if (id < 0 || (uint32_t)id >= family->ncodes) return -1;
    image_u8_t *im = apriltag_to_image(family, id);
    for (int y = 0; y < im->height; y++)
        for (int x = 0; x < im->width; x++) out[y * im->width + x] = im->buf[y * im->stride + x];
    image_u8_destroy(im);
    return 0;
}
