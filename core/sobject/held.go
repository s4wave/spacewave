package sobject

import (
	"context"
	"sync"

	"github.com/aperturerobotics/util/ccontainer"
)

// SOHeldPhase names what a host holds of a shared object.
type SOHeldPhase uint8

const (
	// SOHeldHydrated holds accepted content: the state replay watchers see.
	SOHeldHydrated SOHeldPhase = iota
	// SOHeldAnchorOnly holds verified authority without content: the
	// accepted config and the key epochs, from a durable anchor. Peer
	// synchronization may admit peers and import a candidate proven from it,
	// but the state is never published to replay watchers or advertised.
	SOHeldAnchorOnly
)

// SOHeld is the authority a host holds, with its phase. Its state is
// immutable, like a published SOState. In SOHeldAnchorOnly the state carries
// only Config and KeyEpochs.
type SOHeld struct {
	// State is the held state. It is non-nil.
	State *SOState
	// Phase says whether State carries accepted content.
	Phase SOHeldPhase
}

// GetState returns the held state, or nil for a nil value.
func (h *SOHeld) GetState() *SOState {
	if h == nil {
		return nil
	}
	return h.State
}

// HasContent reports whether the held state is accepted content.
func (h *SOHeld) HasContent() bool {
	return h != nil && h.State != nil && h.Phase == SOHeldHydrated
}

// hydratedWatchable presents a host's content watch as its authority watch,
// for a host whose authority exists only with content. It keeps the value for
// the last state it saw, so an unchanged state keeps its identity.
type hydratedWatchable struct {
	// states is the host's content watch.
	states ccontainer.Watchable[*SOState]
	// mtx guards last.
	mtx sync.Mutex
	// last is the value for last.State.
	last *SOHeld
}

// held returns the value for state, reusing the last one for the same state.
func (w *hydratedWatchable) held(state *SOState) *SOHeld {
	// No state is no authority.
	if state == nil {
		return nil
	}

	// Keep the identity of an unchanged state's value.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.last == nil || w.last.State != state {
		w.last = &SOHeld{State: state}
	}
	return w.last
}

// GetValue returns the current value.
func (w *hydratedWatchable) GetValue() *SOHeld {
	return w.held(w.states.GetValue())
}

// WaitValueWithValidator waits for a value that valid accepts.
func (w *hydratedWatchable) WaitValueWithValidator(ctx context.Context, valid func(*SOHeld) (bool, error), errCh <-chan error) (*SOHeld, error) {
	state, err := w.states.WaitValueWithValidator(ctx, func(state *SOState) (bool, error) {
		return valid(w.held(state))
	}, errCh)
	return w.held(state), err
}

// WaitValue waits for a non-nil value.
func (w *hydratedWatchable) WaitValue(ctx context.Context, errCh <-chan error) (*SOHeld, error) {
	state, err := w.states.WaitValue(ctx, errCh)
	return w.held(state), err
}

// WaitValueChange waits for a value other than old.
func (w *hydratedWatchable) WaitValueChange(ctx context.Context, old *SOHeld, errCh <-chan error) (*SOHeld, error) {
	state, err := w.states.WaitValueChange(ctx, old.GetState(), errCh)
	return w.held(state), err
}

// WaitValueEmpty waits for an empty value.
func (w *hydratedWatchable) WaitValueEmpty(ctx context.Context, errCh <-chan error) error {
	return w.states.WaitValueEmpty(ctx, errCh)
}

// _ is a type assertion
var _ ccontainer.Watchable[*SOHeld] = (*hydratedWatchable)(nil)
