package virtual

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"io"
	"math"
	"slices"
	"sync"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/s4wave/spacewave/core/track"
)

// queuedFrame holds one encoded frame waiting for the single frametrack reader.
type queuedFrame struct {
	// format describes the codec and resolution on keyframes.
	format *frametrack.PictureFormat
	// frame is the immutable track.Frame payload.
	frame *track.Frame
}

// VirtualDisplaySource feeds encoded or raw headless Wayland frames from a
// sandbox directly into Spacewave's core/frametrack pipeline with drop-oldest
// backpressure and zero World commits.
type VirtualDisplaySource struct {
	// encoder records the active hardware (VAAPI) or software (x264/JPEG) selection.
	encoder EncoderSelection
	// onKeyframeRequest optionally notifies an external encoder to emit an IDR.
	onKeyframeRequest func()
	// ready signals the single ReadFrame consumer whenever a frame is queued or
	// the source closes.
	ready chan struct{}

	// mtx guards latest, waitingIDR, closed, and dropped.
	mtx sync.Mutex
	// latest holds the most recent frame (drop-oldest single-slot backpressure).
	latest *queuedFrame
	// waitingIDR drops delta frames until an independently decodable keyframe arrives.
	waitingIDR bool
	// closed marks the source permanently stopped.
	closed bool
	// dropped counts frames superseded before the reader consumed them.
	dropped uint64
}

// NewVirtualDisplaySource constructs a VirtualDisplaySource using the selected
// encoder backend and optional keyframe request callback.
func NewVirtualDisplaySource(encoder EncoderSelection, onKeyframeRequest func()) *VirtualDisplaySource {
	return &VirtualDisplaySource{
		encoder:           encoder,
		onKeyframeRequest: onKeyframeRequest,
		ready:             make(chan struct{}, 1),
	}
}

// Encoder returns the active hardware or software encoder selection.
func (s *VirtualDisplaySource) Encoder() EncoderSelection {
	return s.encoder
}

// DroppedFrames returns the number of frames dropped due to drop-oldest
// backpressure while viewers were slower than capture.
func (s *VirtualDisplaySource) DroppedFrames() uint64 {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.dropped
}

// CanRequestKeyframe reports true for H.264 streams that support on-demand IDR
// frames and false for all-keyframe JPEG streams.
func (s *VirtualDisplaySource) CanRequestKeyframe() bool {
	return s.encoder.Codec == frametrack.Codec_CODEC_H264_AVC
}

// PushEncodedFrame publishes one encoded H.264 or JPEG frame into the source,
// cloning data so the caller can reuse its buffer and dropping any unconsumed
// older frame under backpressure.
func (s *VirtualDisplaySource) PushEncodedFrame(
	format *frametrack.PictureFormat,
	data []byte,
	keyframe bool,
	capturedAt time.Time,
) bool {
	// Clone the frame bytes and default the capture timestamp outside the lock.
	if len(data) == 0 {
		return false
	}
	if capturedAt.IsZero() {
		capturedAt = time.Now()
	}
	qf := &queuedFrame{
		format: format,
		frame: &track.Frame{
			CapturedAt: timestamp.New(capturedAt),
			Keyframe:   keyframe,
			Data:       slices.Clone(data),
		},
	}

	// Store as the latest frame, dropping deltas while waiting for an IDR.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return false
	}
	if s.waitingIDR {
		if !keyframe {
			s.dropped++
			s.mtx.Unlock()
			return false
		}
		s.waitingIDR = false
	}
	if s.latest != nil {
		s.dropped++
	}
	s.latest = qf
	s.mtx.Unlock()

	// Wake the single ReadFrame waiter without blocking capture.
	select {
	case s.ready <- struct{}{}:
	default:
	}
	return true
}

// PushRawImage encodes img as a standalone JPEG keyframe and publishes it into
// the virtual display source without touching World state.
func (s *VirtualDisplaySource) PushRawImage(img image.Image, capturedAt time.Time) error {
	// Encode the image into a standalone JPEG frame outside the source lock.
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return err
	}
	bounds := img.Bounds()
	format := &frametrack.PictureFormat{
		Codec:  frametrack.Codec_CODEC_JPEG,
		Width:  clampUint32(bounds.Dx()),
		Height: clampUint32(bounds.Dy()),
	}
	s.PushEncodedFrame(format, buf.Bytes(), true, capturedAt)
	return nil
}

// clampUint32 converts an int to uint32 without overflow or underflow.
func clampUint32(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if uint64(n) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

// ReadFrame waits for the next picture or returns io.EOF once closed.
func (s *VirtualDisplaySource) ReadFrame(ctx context.Context) (*frametrack.PictureFormat, *track.Frame, error) {
	// Loop until a frame is available, the source closes, or ctx cancels.
	for {
		s.mtx.Lock()
		if s.latest != nil {
			qf := s.latest
			s.latest = nil
			s.mtx.Unlock()
			return qf.format, qf.frame, nil
		}
		if s.closed {
			s.mtx.Unlock()
			return nil, nil, io.EOF
		}
		s.mtx.Unlock()

		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-s.ready:
		}
	}
}

// RequestKeyframe asks the encoder for an IDR frame without blocking viewers.
func (s *VirtualDisplaySource) RequestKeyframe() {
	// Mark waitingIDR for H.264 streams and notify the optional encoder hook.
	if !s.CanRequestKeyframe() {
		return
	}
	s.mtx.Lock()
	alreadyWaiting := s.waitingIDR
	s.waitingIDR = true
	s.mtx.Unlock()
	if !alreadyWaiting && s.onKeyframeRequest != nil {
		s.onKeyframeRequest()
	}
}

// Close stops the virtual display source and wakes any blocked ReadFrame call.
func (s *VirtualDisplaySource) Close() error {
	// Mark the source closed and drop any buffered frame.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return nil
	}
	s.closed = true
	s.latest = nil
	s.mtx.Unlock()

	// Wake any reader waiting on the next frame.
	select {
	case s.ready <- struct{}{}:
	default:
	}
	return nil
}

// _ is a type assertion.
var _ frametrack.Source = (*VirtualDisplaySource)(nil)
