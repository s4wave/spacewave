package virtual

import (
	"context"

	"github.com/s4wave/spacewave/media/frametrack"
)

// Session binds one sandbox's VirtualDisplaySource, refcounted InputSession,
// encoder selection, and headless Wayland compositor config so media/display
// can serve SOURCE_SANDBOX_VIRTUAL directly into DisplayResourceService.
type Session struct {
	// source feeds frames into media/frametrack.
	source *VirtualDisplaySource
	// input tracks refcounted held keys and buttons across connected viewers.
	input *InputSession
	// cursors deduplicates and fans out hardware cursor-shape bitmaps.
	cursors *CursorHub
	// audio fans out live PCM audio chunks to connected display viewers.
	audio *AudioHub
	// compositor holds the headless Wayland compositor configuration.
	compositor CompositorConfig
	// encoder holds the active hardware or software encoder selection.
	encoder EncoderSelection
}

// NewSession constructs a live virtual display session pairing source and input.
func NewSession(
	ctx context.Context,
	compositor CompositorConfig,
	encoder EncoderSelection,
	dispatcher InputDispatcher,
	onKeyframeRequest func(),
) *Session {
	// Bind closed-loop FrameAck feedback by default; fixed-resolution sessions
	// opt into DisplayResize via EnableResize so pointer coordinates stay 1:1.
	n := compositor.Normalize()
	source := NewVirtualDisplaySource(encoder, onKeyframeRequest)
	source.Pacer().SetBaseFPS(n.RefreshHz)
	input := NewInputSession(ctx, n.Width, n.Height, dispatcher)
	input.SetFeedbackHooks(func(ack *frametrack.FrameAck) {
		source.RecordFrameAck(ack)
	}, nil)
	return &Session{
		source:     source,
		input:      input,
		cursors:    NewCursorHub(),
		audio:      NewAudioHub(),
		compositor: n,
		encoder:    encoder,
	}
}

// EnableResize wires dynamic HiDPI DisplayResize requests from viewers through
// VirtualDisplaySource and updates InputSession pointer bounds in lockstep.
func (s *Session) EnableResize(cb func(width, height, scaleMilli uint32)) {
	s.source.SetResizeCallback(cb)
	s.input.SetFeedbackHooks(func(ack *frametrack.FrameAck) {
		s.source.RecordFrameAck(ack)
	}, s.source.ApplyResize)
}

// Source returns the frametrack.Source for this virtual display session.
func (s *Session) Source() *VirtualDisplaySource {
	return s.source
}

// NewInput creates a per-viewer frametrack.InputSink bound to this session.
func (s *Session) NewInput() frametrack.InputSink {
	return s.input.NewInput()
}

// RevokeLease revokes active input leases and releases every held key and
// pointer button across all connected viewers.
func (s *Session) RevokeLease(cause error) error {
	return s.input.RevokeLease(cause)
}

// Compositor returns the normalized headless Wayland compositor configuration.
func (s *Session) Compositor() CompositorConfig {
	return s.compositor
}

// Encoder returns the active encoder selection.
func (s *Session) Encoder() EncoderSelection {
	return s.encoder
}

// PublishCursor publishes a cursor-shape bitmap to all connected viewers,
// deduplicating identical shapes by content hash.
func (s *Session) PublishCursor(img *frametrack.CursorImage) bool {
	if s == nil || s.cursors == nil {
		return false
	}
	return s.cursors.Publish(img)
}

// SubscribeCursor subscribes one viewer to deduplicated cursor-shape updates.
func (s *Session) SubscribeCursor() (<-chan *frametrack.CursorImage, func()) {
	if s == nil || s.cursors == nil {
		ch := make(chan *frametrack.CursorImage)
		close(ch)
		return ch, func() {}
	}
	return s.cursors.Subscribe()
}

// PublishAudio publishes one live PCM audio chunk to all connected viewers.
func (s *Session) PublishAudio(frame *frametrack.AudioFrame) {
	if s == nil || s.audio == nil {
		return
	}
	s.audio.Publish(frame)
}

// SubscribeAudio subscribes one viewer to live PCM audio chunks.
func (s *Session) SubscribeAudio() (<-chan *frametrack.AudioFrame, func()) {
	if s == nil || s.audio == nil {
		ch := make(chan *frametrack.AudioFrame)
		close(ch)
		return ch, func() {}
	}
	return s.audio.Subscribe()
}

// Close revokes active input leases (releasing all held keys and buttons) and
// closes the cursor hub, audio hub, and frame source.
func (s *Session) Close() error {
	_ = s.input.RevokeLease(context.Canceled)
	if s.cursors != nil {
		s.cursors.Close()
	}
	if s.audio != nil {
		s.audio.Close()
	}
	return s.source.Close()
}
