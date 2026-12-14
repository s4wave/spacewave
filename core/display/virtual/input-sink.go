package virtual

import (
	"context"
	"errors"
	"math"

	"github.com/s4wave/spacewave/core/frametrack"
)

// VirtualInputSink owns the held keys and buttons for one connected viewer and
// implements frametrack.InputSink.
type VirtualInputSink struct {
	// session serializes this viewer with sibling viewers of the same display.
	session *InputSession
	// held records the keys and buttons currently held by this viewer.
	held map[inputCode]struct{}
}

// Send applies one validated frametrack.Input event to the virtual display in
// arrival order while updating per-viewer and session refcounts.
func (v *VirtualInputSink) Send(ctx context.Context, event *frametrack.Input) error {
	// Reject events after caller cancellation or lease revocation.
	s := v.session
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.ending.Load() || s.ctx.Err() != nil {
		return context.Canceled
	}

	// Forward closed-loop viewer FrameAck telemetry without acquiring s.mtx so
	// pointer or key RPCs never delay pacing feedback.
	if ack := event.GetAck(); ack != nil {
		if fn := s.onAck.Load(); fn != nil && *fn != nil {
			(*fn)(ack)
		}
		return nil
	}

	// Serialize pointer, key, and resize transitions under the session lock.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.ending.Load() || s.ctx.Err() != nil {
		return context.Canceled
	}

	// Apply pointer motion first, then reconcile every DOM pointer button bit.
	if pointer := event.GetPointer(); pointer != nil {
		x := math.Min(float64(s.width-1), float64(pointer.GetX())*float64(s.width))
		y := math.Min(float64(s.height-1), float64(pointer.GetY())*float64(s.height))
		if s.dispatcher != nil {
			if err := s.dispatcher.MovePointer(ctx, x, y); err != nil {
				return err
			}
		}
		for bit, code := range pointerButtons {
			if err := v.setPressedLocked(ctx, inputCode{code: code, button: true}, pointer.GetButtons()&(1<<bit) != 0); err != nil {
				return err
			}
		}
		return nil
	}

	// Forward physical key transitions and let the compositor own auto-repeat.
	if key := event.GetKey(); key != nil && !key.GetRepeat() {
		if code := evdevKeycodes[key.GetCode()]; code != 0 {
			return v.setPressedLocked(ctx, inputCode{code: code}, key.GetPressed())
		}
		return nil
	}

	// Apply dynamic HiDPI DisplayResize only when a resize hook updates the
	// underlying compositor; fixed-resolution sessions keep s.width and s.height
	// aligned with their dispatcher so normalized pointer coordinates stay 1:1.
	if resize := event.GetResize(); resize != nil {
		if s.onResize != nil {
			w, h, _ := s.onResize(resize.GetWidth(), resize.GetHeight(), resize.GetScaleMilli())
			if w > 0 && h > 0 {
				s.width = w
				s.height = h
			}
		}
		return nil
	}
	return nil
}

// Close releases every key and pointer button held solely by this viewer when
// the viewer disconnects.
func (v *VirtualInputSink) Close() error {
	// Acquire the session lock and release all remaining held codes.
	s := v.session
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.ending.Load() {
		clear(v.held)
		return nil
	}

	// Emit explicit releases for every code whose refcount transitions 1 -> 0.
	var err error
	for code := range v.held {
		err = errors.Join(err, v.setPressedLocked(context.Background(), code, false))
	}
	return err
}

// setPressedLocked updates this viewer's vote and the session refcount under
// s.mtx, emitting compositor transitions only on 0 -> 1 and 1 -> 0 edges.
func (v *VirtualInputSink) setPressedLocked(ctx context.Context, code inputCode, pressed bool) error {
	// Skip duplicate states that do not change this viewer's vote.
	_, held := v.held[code]
	if held == pressed {
		return nil
	}

	// Dispatch press only on 0 -> 1 and release only on 1 -> 0.
	s := v.session
	count := s.pressed[code]
	if pressed && count == 0 {
		if err := s.dispatchPress(ctx, code, true); err != nil {
			return err
		}
	}
	if !pressed && count == 1 {
		if err := s.dispatchPress(ctx, code, false); err != nil {
			return err
		}
	}

	// Commit the refcount update after the dispatcher accepts the transition.
	switch {
	case pressed:
		v.held[code] = struct{}{}
		s.pressed[code] = count + 1
	case count <= 1:
		delete(v.held, code)
		delete(s.pressed, code)
	default:
		delete(v.held, code)
		s.pressed[code] = count - 1
	}
	return nil
}

// _ is a type assertion.
var _ frametrack.InputSink = (*VirtualInputSink)(nil)
