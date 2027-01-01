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
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
)

// queuedFrame holds one encoded frame waiting for the single frametrack reader.
type queuedFrame struct {
	// format describes the codec and resolution on keyframes.
	format *frametrack.PictureFormat
	// frame is the immutable track.Frame payload.
	frame *track.Frame
}

const (
	// minDisplayWidth and maxDisplayWidth bound dynamic HiDPI DisplayResize requests.
	minDisplayWidth  uint32 = 320
	maxDisplayWidth  uint32 = 3840
	minDisplayHeight uint32 = 240
	maxDisplayHeight uint32 = 2400
	// dropIDRCooldown rate-limits viewer-dropped FrameAck IDR recovery requests.
	dropIDRCooldown = 250 * time.Millisecond
)

// NormalizeDisplayResize clamps a DisplayResize request to safe even H.264
// pixel dimensions and a valid HiDPI scale factor (1000..4000 milli-scale).
func NormalizeDisplayResize(width, height, scaleMilli uint32) (uint32, uint32, uint32) {
	// Clamp width and height and round down to even H.264 macroblock boundaries.
	w := min(max(width, minDisplayWidth), maxDisplayWidth) &^ 1
	h := min(max(height, minDisplayHeight), maxDisplayHeight) &^ 1
	if scaleMilli == 0 {
		scaleMilli = 1000
	}
	scaleMilli = min(max(scaleMilli, 1000), 4000)
	return w, h, scaleMilli
}

// VirtualDisplaySource feeds encoded or raw headless Wayland frames from a
// sandbox directly into Spacewave's media/frametrack pipeline with single-slot
// backpressure, closed-loop FrameAck pacing, dynamic HiDPI DisplayResize, and
// zero World commits.
type VirtualDisplaySource struct {
	// encoder records the active hardware (VAAPI) or software (x264/JPEG) selection.
	encoder EncoderSelection
	// onKeyframeRequest optionally notifies an external encoder to emit an IDR.
	onKeyframeRequest func()
	// pacer adapts H.264 target bitrate and FPS from viewer FrameAck messages.
	pacer *FramePacer
	// ready signals the single ReadFrame consumer whenever a frame is queued or
	// the source closes.
	ready chan struct{}

	// mtx guards onKeyframeRequest and the fields below.
	mtx sync.Mutex
	// latest holds the frame that the reader has yet to take.
	latest *queuedFrame
	// broken drops delta frames after a lost one, until a keyframe arrives.
	broken bool
	// keyRequested records that the encoder owes a keyframe.
	keyRequested bool
	// lastDropIDR rate-limits recovery IDR requests triggered by dropped FrameAcks.
	lastDropIDR time.Time
	// closed marks the source permanently stopped.
	closed bool
	// dropped counts the frames that never reached the reader.
	dropped uint64
	// onResize optionally notifies the headless Wayland compositor to resize its output.
	onResize func(width, height, scaleMilli uint32)
	// width, height, and scaleMilli track the most recently negotiated virtual output geometry.
	width      uint32
	height     uint32
	scaleMilli uint32
}

// NewVirtualDisplaySource constructs a VirtualDisplaySource using the selected
// encoder backend and optional keyframe request callback.
func NewVirtualDisplaySource(encoder EncoderSelection, onKeyframeRequest func()) *VirtualDisplaySource {
	return &VirtualDisplaySource{
		encoder:           encoder,
		onKeyframeRequest: onKeyframeRequest,
		pacer:             NewFramePacer(defaultTargetBitrateKbps, DefaultRefreshHz),
		ready:             make(chan struct{}, 1),
		width:             DefaultWidth,
		height:            DefaultHeight,
		scaleMilli:        1000,
	}
}

// Pacer returns the closed-loop FramePacer for this virtual display source.
func (s *VirtualDisplaySource) Pacer() *FramePacer {
	return s.pacer
}

// RecordFrameAck feeds one viewer FrameAck into the closed-loop pacer and
// triggers a rate-limited recovery IDR when the viewer reports a dropped frame
// (which cuts WebCodecs H.264 decoding until the next keyframe).
func (s *VirtualDisplaySource) RecordFrameAck(ack *frametrack.FrameAck) PacerState {
	// Update closed-loop bitrate/FPS pacing first.
	state := s.pacer.RecordAck(ack)
	if ack == nil || !ack.GetDropped() || !s.CanRequestKeyframe() {
		return state
	}

	// Rate-limit drop-triggered recovery IDRs so a burst drop emits one IDR.
	now := time.Now()
	s.mtx.Lock()
	due := s.lastDropIDR.IsZero() || now.Sub(s.lastDropIDR) >= dropIDRCooldown
	if due {
		s.lastDropIDR = now
	}
	s.mtx.Unlock()
	if due {
		s.RequestKeyframe()
	}
	return state
}

// SetKeyframeCallback updates the optional non-blocking callback invoked when
// the source requests an on-demand IDR keyframe from its encoder.
func (s *VirtualDisplaySource) SetKeyframeCallback(cb func()) {
	s.mtx.Lock()
	s.onKeyframeRequest = cb
	s.mtx.Unlock()
}

// SetResizeCallback registers a hook invoked when a viewer sends DisplayResize.
func (s *VirtualDisplaySource) SetResizeCallback(cb func(width, height, scaleMilli uint32)) {
	s.mtx.Lock()
	s.onResize = cb
	s.mtx.Unlock()
}

// ApplyResize clamps the requested virtual output size to even H.264 dimensions,
// updates the source geometry, invokes the optional compositor resize hook, and
// requests an IDR keyframe for the new resolution.
func (s *VirtualDisplaySource) ApplyResize(width, height, scaleMilli uint32) (uint32, uint32, uint32) {
	// Normalize dimensions and record the updated geometry under the lock.
	w, h, scale := NormalizeDisplayResize(width, height, scaleMilli)
	s.mtx.Lock()
	changed := w != s.width || h != s.height || scale != s.scaleMilli
	s.width = w
	s.height = h
	s.scaleMilli = scale
	cb := s.onResize
	s.mtx.Unlock()

	// Notify the compositor hook and request a fresh IDR frame when geometry changed.
	if changed {
		if cb != nil {
			cb(w, h, scale)
		}
		s.RequestKeyframe()
	}
	return w, h, scale
}

// Geometry returns the current negotiated virtual output width, height, and scale_milli.
func (s *VirtualDisplaySource) Geometry() (width, height, scaleMilli uint32) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.width, s.height, s.scaleMilli
}

// Encoder returns the active hardware or software encoder selection.
func (s *VirtualDisplaySource) Encoder() EncoderSelection {
	return s.encoder
}

// DroppedFrames returns the number of frames that never reached the reader,
// because it or the acknowledging viewers were slower than capture.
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
// cloning data so the caller can reuse its buffer. It reports whether the frame
// was queued.
func (s *VirtualDisplaySource) PushEncodedFrame(
	format *frametrack.PictureFormat,
	data []byte,
	keyframe bool,
	capturedAt time.Time,
) bool {
	return s.PushEncodedFrameTimed(format, data, keyframe, capturedAt, 0, 0)
}

// PushEncodedFrameTimed publishes one encoded frame along with optional Unix
// microsecond capture and encode-completion timestamps for latency telemetry,
// cloning data so the caller can reuse its buffer.
func (s *VirtualDisplaySource) PushEncodedFrameTimed(
	format *frametrack.PictureFormat,
	data []byte,
	keyframe bool,
	capturedAt time.Time,
	capturedAtUs, encodedAtUs int64,
) bool {
	if len(data) == 0 {
		return false
	}
	return s.PushOwnedEncodedFrameTimed(format, slices.Clone(data), keyframe, capturedAt, capturedAtUs, encodedAtUs)
}

// PushOwnedEncodedFrameTimed publishes one encoded frame whose byte slice is
// already exclusively owned and immutable, avoiding a per-frame copy.
// A keyframe replaces a frame that the reader has yet to take. A delta never
// does, as it may decode from that frame: it is dropped instead, like all
// further deltas until the next keyframe.
func (s *VirtualDisplaySource) PushOwnedEncodedFrameTimed(
	format *frametrack.PictureFormat,
	data []byte,
	keyframe bool,
	capturedAt time.Time,
	capturedAtUs, encodedAtUs int64,
) bool {
	// Default the capture timestamp outside the lock.
	if len(data) == 0 {
		return false
	}
	if capturedAt.IsZero() {
		capturedAt = time.Now()
	}
	qf := &queuedFrame{
		format: format,
		frame: &track.Frame{
			CapturedAt:   timestamp.New(capturedAt),
			Keyframe:     keyframe,
			Data:         data,
			CapturedAtUs: capturedAtUs,
			EncodedAtUs:  encodedAtUs,
		},
	}

	// Drop a delta that the reader or an acknowledging viewer has no room for,
	// and request a recovery IDR outside the source lock.
	s.mtx.Lock()
	if s.closed {
		s.mtx.Unlock()
		return false
	}
	if !keyframe && (s.broken || s.latest != nil || (s.CanRequestKeyframe() && s.pacer.ShouldPaceBack())) {
		s.broken = true
		s.dropped++
		requestKeyframe := s.takeKeyframeRequest()
		s.mtx.Unlock()
		requestKeyframe()
		return false
	}

	// Publish the newest frame slot. A keyframe ends any gap before it.
	if keyframe {
		s.broken, s.keyRequested = false, false
		s.pacer.ResetInFlight()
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
	// Encode the image into a pre-sized standalone JPEG frame outside the lock,
	// then transfer ownership directly without copying the encoded bytes again.
	bounds := img.Bounds()
	var buf bytes.Buffer
	buf.Grow(max(4096, bounds.Dx()*bounds.Dy()/4))
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return err
	}
	format := &frametrack.PictureFormat{
		Codec:  frametrack.Codec_CODEC_JPEG,
		Width:  clampUint32(bounds.Dx()),
		Height: clampUint32(bounds.Dy()),
	}
	s.PushOwnedEncodedFrameTimed(format, buf.Bytes(), true, capturedAt, 0, 0)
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
			qf.frame.FrameIndex = s.pacer.NextFrameSequence()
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
// Deltas go on until it arrives, for the viewers that can still decode them.
func (s *VirtualDisplaySource) RequestKeyframe() {
	s.mtx.Lock()
	requestKeyframe := s.takeKeyframeRequest()
	s.mtx.Unlock()
	requestKeyframe()
}

// takeKeyframeRequest returns the call that asks the encoder for a keyframe. It
// does nothing when the encoder owes one already or takes no requests. The
// caller holds s.mtx, and calls the result after letting go of it.
func (s *VirtualDisplaySource) takeKeyframeRequest() func() {
	if s.keyRequested || s.onKeyframeRequest == nil || !s.CanRequestKeyframe() {
		return func() {}
	}
	s.keyRequested = true
	return s.onKeyframeRequest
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
