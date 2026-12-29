//go:build linux && cgo && vaapi

// Command spacewave-vaapi-encoder encodes QEMU DMA-BUF scanouts directly on the
// host GPU via VA-API (AV_PIX_FMT_DRM_PRIME -> scale_vaapi -> h264_vaapi) so
// cmd/spacewave stays pure Go (CGO_ENABLED=0) while achieving <= 4 ms hardware
// H.264 encode latency with zero CPU pixel copies.
package main

/*
#cgo pkg-config: libavcodec libavfilter libavutil libva libva-drm
#include <stdlib.h>
#include "encoder.h"
*/
import "C"

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/display/vaapiwire"
	"golang.org/x/sys/unix"
)

const (
	// controlFD is the inherited Unix SEQPACKET control socket carrying
	// SetDMABUF (with SCM_RIGHTS fds), Encode, and Stop messages.
	controlFD = 3
)

// main parses flags and either runs the standalone zero-copy VA-API benchmark
// or serves DMA-BUF encode requests from controlFD to stdout.
func main() {
	// Parse render-node and benchmark CLI flags.
	renderNode := flag.String("render-node", "/dev/dri/renderD128", "DRM render node path")
	bench := flag.Bool("bench", false, "run standalone zero-copy DRM_PRIME->VAAPI benchmark")
	benchWidth := flag.Uint("width", 2560, "benchmark width")
	benchHeight := flag.Uint("height", 1440, "benchmark height")
	benchFrames := flag.Int("frames", 60, "benchmark frame count")
	flag.Parse()

	// Run the requested mode and report fatal errors on stderr.
	if err := run(*renderNode, *bench, uint32(*benchWidth), uint32(*benchHeight), *benchFrames); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

// run opens the VA-API hardware encoder and runs either the benchmark or the
// live IPC encode loop.
func run(renderNode string, bench bool, bw, bh uint32, bframes int) error {
	// Open the VA-API render device.
	signal.Ignore(syscall.SIGPIPE)
	var errBuf [256]C.char
	cNode := C.CString(renderNode)
	defer C.free(unsafe.Pointer(cNode))
	enc := C.vaapi_encoder_open(cNode, &errBuf[0], C.size_t(len(errBuf)))
	if enc == nil {
		return errors.Errorf("vaapi open %s: %s", renderNode, C.GoString(&errBuf[0]))
	}
	defer C.vaapi_encoder_close(enc)

	// Run standalone benchmark when requested.
	if bench {
		return runBench(enc, bw, bh, bframes)
	}

	// Serve SetDMABUF / Encode / Stop commands from inherited controlFD.
	return serveLoop(enc)
}

// runBench runs a zero-copy DRM_PRIME -> VA-API benchmark and prints latency percentiles.
func runBench(enc *C.VaapiEncoder, width, height uint32, nFrames int) error {
	// Run the native C zero-copy benchmark loop into samples.
	var errBuf [256]C.char
	samples := make([]C.int64_t, nFrames)
	if C.vaapi_encoder_bench(enc, C.uint32_t(width), C.uint32_t(height), C.int(nFrames), &samples[0], &errBuf[0], C.size_t(len(errBuf))) < 0 {
		return errors.Errorf("vaapi bench: %s", C.GoString(&errBuf[0]))
	}

	// Copy and sort per-frame durations to compute p50, p95, and max.
	us := make([]int64, nFrames)
	for i, s := range samples {
		us[i] = int64(s)
	}
	slices.Sort(us)

	// Format and print summary latency metrics.
	p50 := float64(us[len(us)/2]) / 1000.0
	p95 := float64(us[(len(us)*95)/100]) / 1000.0
	maxMs := float64(us[len(us)-1]) / 1000.0
	firstMs := float64(samples[0]) / 1000.0
	fmt.Printf("VAAPI_BENCH_OK %dx%d frames=%d first=%.2fms p50=%.2fms p95=%.2fms max=%.2fms\n",
		width, height, nFrames, firstMs, p50, p95, maxMs)
	return nil
}

// serveLoop receives fixed binary commands and SCM_RIGHTS DMA-BUF fds from
// controlFD and writes framed AVCC packets to stdout.
func serveLoop(enc *C.VaapiEncoder) error {
	var (
		msgBuf  [256]byte
		oobBuf  [128]byte
		errBuf  [256]C.char
		conv    vaapiwire.AnnexBConverter
		fw      vaapiwire.FrameWriter
		curW    uint32
		curH    uint32
		curRate uint32 = 12000
	)

	// Process one control message at a time in arrival order until EOF or OpStop.
	for {
		n, oobn, _, _, err := unix.Recvmsg(controlFD, msgBuf[:], oobBuf[:], unix.MSG_CMSG_CLOEXEC)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return errors.Wrap(err, "recvmsg control")
		}
		if n == 0 {
			return nil
		}

		// Extract any passed SCM_RIGHTS file descriptors and guarantee cleanup.
		fds, err := parsePassedFDs(oobBuf[:oobn])
		if err != nil {
			return err
		}

		// Dispatch SetDMABUF, Encode, or Stop.
		switch msgBuf[0] {
		case vaapiwire.OpStop:
			closeFDs(fds)
			return nil

		case vaapiwire.OpSetDMABUF:
			msg, err := vaapiwire.UnmarshalSetDMABUF(msgBuf[:n])
			if err != nil {
				closeFDs(fds)
				return err
			}
			if len(fds) < int(msg.NumPlanes) || msg.NumPlanes < 1 || msg.NumPlanes > 4 {
				closeFDs(fds)
				return errors.Errorf("dmabuf fd count mismatch: got=%d want=%d", len(fds), msg.NumPlanes)
			}
			var cFds [4]C.int
			var cOff [4]C.uint32_t
			var cStr [4]C.uint32_t
			for i := range int(msg.NumPlanes) {
				cFds[i] = C.int(fds[i])
				cOff[i] = C.uint32_t(msg.Offsets[i])
				cStr[i] = C.uint32_t(msg.Strides[i])
			}
			y0 := C.int(0)
			if msg.Y0Top {
				y0 = 1
			}
			rc := C.vaapi_encoder_set_dmabuf(
				enc, &cFds[0], C.int(msg.NumPlanes),
				C.uint32_t(msg.Width), C.uint32_t(msg.Height),
				C.uint32_t(msg.BackingWidth), C.uint32_t(msg.BackingHeight),
				C.uint32_t(msg.FourCC), C.uint64_t(msg.Modifier),
				&cOff[0], &cStr[0], y0, C.uint32_t(curRate),
				&errBuf[0], C.size_t(len(errBuf)),
			)
			closeFDs(fds)
			if rc < 0 {
				return errors.Errorf("set dmabuf: %s", C.GoString(&errBuf[0]))
			}
			curW = msg.Width
			curH = msg.Height

		case vaapiwire.OpEncode:
			closeFDs(fds)
			msg, err := vaapiwire.UnmarshalEncode(msgBuf[:n])
			if err != nil {
				return err
			}
			if msg.BitrateKbps >= 500 {
				curRate = msg.BitrateKbps
			}
			forceIDR := C.int(0)
			if msg.ForceIDR {
				forceIDR = 1
			}
			var outPtr *C.uint8_t
			var outLen C.size_t
			var isKey C.int
			rc := C.vaapi_encoder_encode_current(
				enc, forceIDR, C.uint32_t(curRate),
				&outPtr, &outLen, &isKey,
				&errBuf[0], C.size_t(len(errBuf)),
			)
			if rc < 0 {
				return errors.Errorf("encode current: %s", C.GoString(&errBuf[0]))
			}
			encodedUs := time.Now().UnixMicro()
			rawBytes := unsafe.Slice((*byte)(unsafe.Pointer(outPtr)), int(outLen))
			payload, avcC, keyframe := conv.ConvertReuse(rawBytes)
			if len(payload) == 0 {
				continue
			}
			if isKey != 0 {
				keyframe = true
			}
			err = fw.WriteEncodedFrame(os.Stdout, &vaapiwire.EncodedFrame{
				Keyframe:     keyframe,
				Width:        curW,
				Height:       curH,
				CapturedAtUs: msg.CapturedAtUs,
				EncodedAtUs:  encodedUs,
				AVCCDesc:     avcC,
				Payload:      payload,
			})
			if err != nil {
				if errors.Is(err, syscall.EPIPE) {
					return nil
				}
				return errors.Wrap(err, "write encoded frame")
			}

		default:
			closeFDs(fds)
			return errors.Errorf("unknown vaapi encoder opcode %d", msgBuf[0])
		}
	}
}

// parsePassedFDs extracts all SCM_RIGHTS file descriptors from socket control data.
func parsePassedFDs(oob []byte) ([]int, error) {
	// Parse Unix ancillary control messages into raw file descriptors.
	if len(oob) == 0 {
		return nil, nil
	}
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, errors.Wrap(err, "parse socket control message")
	}

	// Collect all SCM_RIGHTS descriptors, closing any already parsed on error.
	var fds []int
	for _, m := range msgs {
		parsed, err := unix.ParseUnixRights(&m)
		if err != nil {
			closeFDs(fds)
			return nil, errors.Wrap(err, "parse unix rights")
		}
		fds = append(fds, parsed...)
	}
	return fds, nil
}

// closeFDs closes every valid file descriptor in fds.
func closeFDs(fds []int) {
	for _, fd := range fds {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}
}
