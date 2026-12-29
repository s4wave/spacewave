// Package virtual implements a headless Wayland VirtualDisplaySource and
// refcounted VirtualInputSink that feed sandbox display frames directly into
// Spacewave's media/frametrack pipeline without World commits.
package virtual

import (
	"strconv"

	"github.com/s4wave/spacewave/media/frametrack"
)

// EncoderBackend selects how virtual display frames are encoded before entering
// media/frametrack.
type EncoderBackend string

const (
	// EncoderVAAPI uses Linux GPU VAAPI H.264 hardware encoding when a graphics
	// card is reserved for the sandbox.
	EncoderVAAPI EncoderBackend = "vaapi-h264"
	// EncoderSoftwareX264 uses CPU x264 H.264 encoding when no GPU card is
	// reserved or VAAPI is unavailable.
	EncoderSoftwareX264 EncoderBackend = "software-x264"
	// EncoderSoftwareJPEG encodes each frame as a standalone JPEG picture.
	EncoderSoftwareJPEG EncoderBackend = "software-jpeg"
)

// EncoderSelection describes the chosen encoder backend, frametrack codec, and
// GStreamer element name for a virtual display session.
type EncoderSelection struct {
	// Backend identifies the selected hardware or software encoder.
	Backend EncoderBackend
	// Codec is the frametrack codec carried in PictureFormat.
	Codec frametrack.Codec
	// HardwareAccelerated reports whether GPU VAAPI hardware encoding is active.
	HardwareAccelerated bool
	// GStreamerElement is the GStreamer encoder element name for H.264 modes.
	GStreamerElement string
}

// SelectEncoder picks VAAPI H.264 when a GPU card is reserved and VAAPI is
// available, falling back to software x264 for H.264 or software JPEG.
func SelectEncoder(gpuCardReserved bool, preferredCodec frametrack.Codec, vaapiAvailable bool) EncoderSelection {
	// Honor an explicit JPEG preference with the standalone software encoder.
	if preferredCodec == frametrack.Codec_CODEC_JPEG {
		return EncoderSelection{
			Backend:             EncoderSoftwareJPEG,
			Codec:               frametrack.Codec_CODEC_JPEG,
			HardwareAccelerated: false,
		}
	}

	// Select VAAPI H.264 only when a GPU card is reserved and VAAPI is ready.
	if gpuCardReserved && vaapiAvailable {
		return EncoderSelection{
			Backend:             EncoderVAAPI,
			Codec:               frametrack.Codec_CODEC_H264_AVC,
			HardwareAccelerated: true,
			GStreamerElement:    "vaapih264enc",
		}
	}

	// Fall back to low-latency software x264 H.264 encoding.
	return EncoderSelection{
		Backend:             EncoderSoftwareX264,
		Codec:               frametrack.Codec_CODEC_H264_AVC,
		HardwareAccelerated: false,
		GStreamerElement:    "x264enc",
	}
}

// BuildGStreamerPipeline returns the GStreamer pipeline description for sel at
// the given resolution and frame rate.
func BuildGStreamerPipeline(sel EncoderSelection, width, height, fps uint32) string {
	// Apply sensible display defaults when dimensions or cadence are omitted.
	if width == 0 {
		width = DefaultWidth
	}
	if height == 0 {
		height = DefaultHeight
	}
	if fps == 0 {
		fps = DefaultRefreshHz
	}
	caps := "video/x-raw,width=" + strconv.FormatUint(uint64(width), 10) +
		",height=" + strconv.FormatUint(uint64(height), 10) +
		",framerate=" + strconv.FormatUint(uint64(fps), 10) + "/1"

	// Select the VAAPI, software x264, or software JPEG GStreamer chain.
	switch sel.Backend {
	case EncoderVAAPI:
		return "pipewiresrc ! " + caps + " ! vaapipostproc ! vaapih264enc rate-control=cbr tune=low-latency ! video/x-h264,stream-format=avc,alignment=au ! fdsink"
	case EncoderSoftwareJPEG:
		return "pipewiresrc ! " + caps + " ! videoconvert ! jpegenc quality=85 ! fdsink"
	default:
		return "pipewiresrc ! " + caps +
			" ! videoconvert ! x264enc tune=zerolatency speed-preset=ultrafast key-int-max=60 ! " +
			"video/x-h264,stream-format=avc,alignment=au ! fdsink"
	}
}
