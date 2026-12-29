package virtual

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/media/frametrack"
)

// inputCode identifies one evdev key or pointer button tracked by InputSession.
type inputCode struct {
	// code is the Linux evdev key or button code.
	code int32
	// button is true for pointer buttons and false for keyboard keys.
	button bool
}

// InputDispatcher delivers translated pointer and keyboard transitions into a
// sandbox virtual display compositor or GuestBridge input endpoint.
type InputDispatcher interface {
	// MovePointer moves the virtual pointer to absolute logical coordinates (x, y).
	MovePointer(ctx context.Context, x, y float64) error
	// SetPointerButton sets one evdev pointer button pressed or released.
	SetPointerButton(ctx context.Context, buttonCode int32, pressed bool) error
	// SetKey sets one evdev keyboard keycode pressed or released.
	SetKey(ctx context.Context, keyCode int32, pressed bool) error
}

// ScrollDispatcher is an optional InputDispatcher extension that forwards
// mouse wheel and trackpad scroll deltas (in CSS pixels) to the virtual display.
type ScrollDispatcher interface {
	// Scroll injects a vertical and/or horizontal scroll delta.
	Scroll(ctx context.Context, deltaX, deltaY float64) error
}

// InputSession coordinates refcounted held keys and pointer buttons across all
// admitted display viewers of one sandbox virtual display.
type InputSession struct {
	// ctx is the session lifetime, canceled when the control lease is revoked.
	ctx context.Context
	// cancel terminates ctx on lease revocation or shutdown.
	cancel context.CancelCauseFunc
	// width is the logical display width in pixels.
	width uint32
	// height is the logical display height in pixels.
	height uint32
	// dispatcher applies deduplicated pointer and key transitions to the sandbox.
	dispatcher InputDispatcher
	// ending prevents new events once lease revocation or shutdown begins.
	ending atomic.Bool

	// mtx serializes pointer motion, button/key refcounts, resize, and lease revocation.
	mtx sync.Mutex
	// pressed tracks the number of connected viewers holding each input code.
	pressed map[inputCode]int
	// onAck atomically stores the optional FrameAck callback so ACK telemetry
	// never blocks behind input dispatcher locks.
	onAck atomic.Pointer[func(*frametrack.FrameAck)]
	// onResize optionally forwards viewer DisplayResize requests to the virtual display source.
	onResize func(width, height, scaleMilli uint32) (uint32, uint32, uint32)
}

// NewInputSession constructs a refcounted input session for a virtual display
// of size width x height dispatching into dispatcher.
func NewInputSession(parent context.Context, width, height uint32, dispatcher InputDispatcher) *InputSession {
	// Apply default parent context and display dimensions before binding cancel.
	if parent == nil {
		parent = context.Background()
	}
	if width == 0 {
		width = DefaultWidth
	}
	if height == 0 {
		height = DefaultHeight
	}
	ctx, cancel := context.WithCancelCause(parent)
	return &InputSession{
		ctx:        ctx,
		cancel:     cancel,
		width:      width,
		height:     height,
		dispatcher: dispatcher,
		pressed:    make(map[inputCode]int),
	}
}

// SetFeedbackHooks binds optional FrameAck and DisplayResize handlers to this
// session so viewer pacing and HiDPI resize updates stay synchronized with
// pointer coordinate mapping.
func (s *InputSession) SetFeedbackHooks(
	onAck func(*frametrack.FrameAck),
	onResize func(width, height, scaleMilli uint32) (uint32, uint32, uint32),
) {
	if onAck != nil {
		s.onAck.Store(&onAck)
	} else {
		s.onAck.Store(nil)
	}
	s.mtx.Lock()
	s.onResize = onResize
	s.mtx.Unlock()
}

// Context returns the session lifetime context canceled on lease revocation.
func (s *InputSession) Context() context.Context {
	return s.ctx
}

// NewInput binds one admitted viewer to this session with its own held-code
// tracking so viewer disconnect releases every key and button held solely by
// that viewer.
func (s *InputSession) NewInput() *VirtualInputSink {
	return &VirtualInputSink{
		session: s,
		held:    make(map[inputCode]struct{}),
	}
}

// HeldCounts returns the current number of distinct held keys and held pointer
// buttons across all connected viewers.
func (s *InputSession) HeldCounts() (keys int, buttons int) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for code := range s.pressed {
		if code.button {
			buttons++
		} else {
			keys++
		}
	}
	return keys, buttons
}

// RevokeLease immediately ends the control lease, emitting an explicit release
// event for every currently held key and pointer button across all viewers so
// zero inputs remain stuck.
func (s *InputSession) RevokeLease(cause error) error {
	// Prevent any concurrent viewer Send from pressing new inputs.
	if !s.ending.CompareAndSwap(false, true) {
		<-s.ctx.Done()
		return nil
	}
	if cause == nil {
		cause = context.Canceled
	}

	// Emit one release per held input code under the input lock, then cancel.
	s.mtx.Lock()
	var releaseErr error
	for code := range s.pressed {
		releaseErr = errors.Join(releaseErr, s.dispatchPress(context.Background(), code, false))
		delete(s.pressed, code)
	}
	s.mtx.Unlock()
	s.cancel(cause)
	return releaseErr
}

// dispatchPress sends one key or button transition to the configured dispatcher.
func (s *InputSession) dispatchPress(ctx context.Context, code inputCode, pressed bool) error {
	if s.dispatcher == nil {
		return nil
	}
	if code.button {
		return s.dispatcher.SetPointerButton(ctx, code.code, pressed)
	}
	return s.dispatcher.SetKey(ctx, code.code, pressed)
}
