package virtual

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/s4wave/spacewave/media/frametrack"
)

// VirtualInputSink owns the held keys and buttons for one connected viewer and
// implements frametrack.InputSink.
type VirtualInputSink struct {
	// session serializes this viewer with sibling viewers of the same display.
	session *InputSession
	// held records the keys and buttons currently held by this viewer.
	held map[inputCode]struct{}
}

// inputTransition records one 0->1 or 1->0 edge to dispatch outside s.mtx.
type inputTransition struct {
	code    inputCode
	pressed bool
}

// Send applies one validated frametrack.Input event to the virtual display in
// arrival order while updating per-viewer and session refcounts without holding
// s.mtx across dispatcher I/O.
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

	// Apply pointer motion and button edges: compute coordinates and refcount
	// transitions under s.mtx, then perform all dispatcher I/O unlocked.
	if pointer := event.GetPointer(); pointer != nil {
		var transitions [len(pointerButtons)]inputTransition
		nTrans := 0
		s.mtx.Lock()
		if s.ending.Load() || s.ctx.Err() != nil {
			s.mtx.Unlock()
			return context.Canceled
		}
		x := math.Min(float64(s.width-1), float64(pointer.GetX())*float64(s.width))
		y := math.Min(float64(s.height-1), float64(pointer.GetY())*float64(s.height))
		dispatcher := s.dispatcher
		for bit, code := range pointerButtons {
			pressed := pointer.GetButtons()&(1<<bit) != 0
			if emit := v.recordVoteLocked(inputCode{code: code, button: true}, pressed); emit {
				transitions[nTrans] = inputTransition{code: inputCode{code: code, button: true}, pressed: pressed}
				nTrans++
			}
		}
		s.mtx.Unlock()

		// Dispatch pointer movement and button edges without holding s.mtx.
		if dispatcher != nil {
			if err := dispatcher.MovePointer(ctx, x, y); err != nil {
				v.rollbackTransitions(transitions[:nTrans])
				return err
			}
		}
		for i := range nTrans {
			if err := s.dispatchPress(ctx, transitions[i].code, transitions[i].pressed); err != nil {
				v.rollbackTransitions(transitions[i:nTrans])
				return err
			}
		}
		return nil
	}

	// Forward physical key transitions outside s.mtx and let the compositor own
	// auto-repeat.
	if key := event.GetKey(); key != nil && !key.GetRepeat() {
		code := evdevKeycodes[key.GetCode()]
		if code == 0 {
			return nil
		}
		ic := inputCode{code: code}
		pressed := key.GetPressed()
		s.mtx.Lock()
		if s.ending.Load() || s.ctx.Err() != nil {
			s.mtx.Unlock()
			return context.Canceled
		}
		emit := v.recordVoteLocked(ic, pressed)
		s.mtx.Unlock()
		if !emit {
			return nil
		}
		if err := s.dispatchPress(ctx, ic, pressed); err != nil {
			v.rollbackTransitions([]inputTransition{{code: ic, pressed: pressed}})
			return err
		}
		return nil
	}

	// Forward mouse wheel and trackpad scroll deltas outside s.mtx.
	if scroll := event.GetScroll(); scroll != nil {
		s.mtx.Lock()
		dispatcher := s.dispatcher
		s.mtx.Unlock()
		if sd, ok := dispatcher.(ScrollDispatcher); ok {
			return sd.Scroll(ctx, float64(scroll.GetDeltaX()), float64(scroll.GetDeltaY()))
		}
		return nil
	}

	// Apply dynamic HiDPI DisplayResize only when a resize hook updates the
	// underlying compositor; fixed-resolution sessions keep s.width and s.height
	// aligned with their dispatcher so normalized pointer coordinates stay 1:1.
	if resize := event.GetResize(); resize != nil {
		s.mtx.Lock()
		onResize := s.onResize
		s.mtx.Unlock()
		if onResize != nil {
			w, h, _ := onResize(resize.GetWidth(), resize.GetHeight(), resize.GetScaleMilli())
			if w > 0 && h > 0 {
				s.mtx.Lock()
				s.width = w
				s.height = h
				s.mtx.Unlock()
			}
		}
		return nil
	}
	return nil
}

// Close releases every key and pointer button held solely by this viewer when
// the viewer disconnects, dispatching releases outside s.mtx.
func (v *VirtualInputSink) Close() error {
	// Snapshot all 1 -> 0 release edges under s.mtx, then release unlocked.
	s := v.session
	s.mtx.Lock()
	if s.ending.Load() {
		clear(v.held)
		s.mtx.Unlock()
		return nil
	}
	var releases []inputCode
	for code := range v.held {
		if v.recordVoteLocked(code, false) {
			releases = append(releases, code)
		}
	}
	s.mtx.Unlock()

	// Emit explicit releases for every code whose refcount transitioned 1 -> 0.
	var err error
	for _, code := range releases {
		err = errors.Join(err, s.dispatchPress(context.Background(), code, false))
	}
	return err
}

// recordVoteLocked updates this viewer's vote and the session refcount under
// s.mtx, returning true when the transition crosses 0 -> 1 or 1 -> 0.
func (v *VirtualInputSink) recordVoteLocked(code inputCode, pressed bool) bool {
	// Skip duplicate states that do not change this viewer's vote.
	_, held := v.held[code]
	if held == pressed {
		return false
	}

	// Update per-viewer and session refcounts and report whether an edge fired.
	s := v.session
	count := s.pressed[code]
	switch {
	case pressed:
		v.held[code] = struct{}{}
		s.pressed[code] = count + 1
		return count == 0
	case count <= 1:
		delete(v.held, code)
		delete(s.pressed, code)
		return count == 1
	default:
		delete(v.held, code)
		s.pressed[code] = count - 1
		return false
	}
}

// rollbackTransitions reverts failed dispatcher edges under s.mtx so held-key
// refcounts remain consistent with the compositor.
func (v *VirtualInputSink) rollbackTransitions(transitions []inputTransition) {
	// Revert transitions in reverse order under the session lock.
	if len(transitions) == 0 {
		return
	}
	s := v.session
	s.mtx.Lock()
	for _, transition := range slices.Backward(transitions) {
		v.recordVoteLocked(transition.code, !transition.pressed)
	}
	s.mtx.Unlock()
}

// _ is a type assertion.
var _ frametrack.InputSink = (*VirtualInputSink)(nil)
