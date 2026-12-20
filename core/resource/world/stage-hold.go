package resource_world

import "sync"

// StageHold keeps every World stage a mount's caller releases until the
// mount's owner closes the hold.
//
// A caller across a Resource boundary, such as a plugin execution, builds
// blocks through a stage and hands their references to its owner, which
// adopts them in a transaction only after the caller has answered. The World
// requires a payload to be held when a commit adopts it (block.NamedRoot
// RequireHeld): a block held only by a released stage may already be on the
// collector's free queue, and the commit is refused with block.ErrRootNotHeld.
// The caller cannot see when its owner adopts the references, so it cannot
// time its release itself.
//
// Invariant: a stage opened through a mount with a hold stays open from its
// open until Close returns, or until the caller releases it, whichever is
// later. The owner calls Close only after it has adopted, or given up on,
// every reference the caller returned. A release after Close happens at once.
//
// Cost: one mutex acquisition and one slice append per released stage. The
// held stages delay collection of what they hold until Close, and no longer
// than the owner's lifetime, such as one execution.
type StageHold struct {
	// mtx guards pending and closed.
	mtx sync.Mutex
	// pending are the releases the caller asked for before Close.
	pending []func()
	// closed is set once Close has run.
	closed bool
}

// NewStageHold returns an open StageHold.
func NewStageHold() *StageHold {
	return &StageHold{}
}

// WithStageHold keeps the stages the mount's callers open until hold closes.
func WithStageHold(hold *StageHold) WorldStateResourceOption {
	return func(r *mountOptions) {
		r.stageHold = hold
	}
}

// deferRelease returns release deferred until the hold closes. A nil hold returns
// release unchanged.
func (h *StageHold) deferRelease(release func()) func() {
	if h == nil {
		return release
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mtx.Lock()
			if !h.closed {
				h.pending = append(h.pending, release)
				h.mtx.Unlock()
				return
			}
			h.mtx.Unlock()
			release()
		})
	}
}

// Close releases every stage the caller released and makes later releases
// immediate. Close is idempotent.
func (h *StageHold) Close() {
	// Take the pending releases and refuse new ones under the lock.
	h.mtx.Lock()
	pending := h.pending
	h.pending, h.closed = nil, true
	h.mtx.Unlock()

	// Release outside the lock, since a release may block on its store.
	for _, release := range pending {
		release()
	}
}
