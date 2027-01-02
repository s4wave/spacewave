// Package session_unlock holds the in-memory PIN unlock handoff shared by
// the provider Session trackers. SessionLock.tla in core/session models it.
package session_unlock

import (
	"context"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/scrub"
)

// Handoff owns a provider Session tracker's PIN unlock state: the pending key
// a locked tracker run blocks on, the running Session that LockSession locked,
// and the self-reference that keeps an unlocked Session mounted.
//
// S is the provider's running Session pointer; its zero value means none.
//
// Invariants:
//   - Secret bytes live exclusively in pending under bcast's lock. Await claims
//     ownership atomically by setting pending to nil, so concurrent Offer,
//     Deliver, MarkLocked, or a second Await can never alias or scrub a claimed
//     buffer.
//   - At most one Session is recorded as locked; ClearLocked forgets it only
//     when it still names the caller, so a stale run cannot clear a newer lock.
//   - MarkLocked scrubs and clears any unconsumed pending key so a key
//     delivered for one run never satisfies the next.
//   - At most one pin is held; Pin releases the pin it replaces.
//   - Pin releases run outside the lock, because a release can drop the last
//     tracker reference and stop the run that would take it.
type Handoff[S comparable] struct {
	// bcast guards every field below and wakes Await when pending becomes ready.
	bcast broadcast.Broadcast
	// pending holds the single unconsumed PIN-unlocked key buffer, or nil.
	pending []byte
	// locked is the running Session LockSession locked, or zero.
	locked S
	// release drops the pinned self-reference, or is nil.
	release func()
}

// NewHandoff constructs a Handoff with no pending key and no pin.
func NewHandoff[S comparable]() *Handoff[S] {
	return &Handoff[S]{}
}

// Await blocks until a key is delivered to this handoff or ctx ends.
// The caller owns the returned bytes and should scrub them.
func (h *Handoff[S]) Await(ctx context.Context) ([]byte, error) {
	// Claim the pending key atomically under the lock or wait for the next signal.
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var out []byte
		var waitCh <-chan struct{}
		h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			if h.pending != nil {
				out = h.pending
				h.pending = nil
				return
			}
			waitCh = getWaitCh()
		})
		if out != nil {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}

// Offer stores a copy of privPEM as the pending key and wakes waiters,
// ignoring any locked Session. Use it to seed a tracker that has never run.
func (h *Handoff[S]) Offer(privPEM []byte) {
	// Replace any unconsumed key with an owned copy and notify waiters.
	copyBuf := make([]byte, len(privPEM))
	copy(copyBuf, privPEM)
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		scrub.Scrub(h.pending)
		h.pending = copyBuf
		broadcast()
	})
}

// Deliver hands a PIN-unlocked key to the tracker run waiting for it, or
// returns the running locked Session, which must install the key itself
// because it no longer awaits the handoff.
func (h *Handoff[S]) Deliver(privPEM []byte) (S, bool) {
	// Prefer the running locked Session; otherwise store an owned copy and wake waiters.
	var target S
	var hasLocked bool
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Route to the locked Session when one is running; otherwise wake waiters.
		var none S
		if h.locked != none {
			target = h.locked
			hasLocked = true
			return
		}
		scrub.Scrub(h.pending)
		copyBuf := make([]byte, len(privPEM))
		copy(copyBuf, privPEM)
		h.pending = copyBuf
		broadcast()
	})
	return target, hasLocked
}

// MarkLocked records s as the running Session LockSession locked and clears
// any unconsumed pending key for the previous run.
func (h *Handoff[S]) MarkLocked(s S) {
	// Record s and scrub any unconsumed key under one guard.
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		scrub.Scrub(h.pending)
		h.pending = nil
		h.locked = s
	})
}

// ClearLocked forgets s as the locked Session once it unlocks or stops.
func (h *Handoff[S]) ClearLocked(s S) {
	// Clear the record only if it still names s.
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if h.locked == s {
			var none S
			h.locked = none
		}
	})
}

// Pin installs release as the pinned self-reference and releases the one it
// replaces.
func (h *Handoff[S]) Pin(release func()) {
	// Swap the pin under the lock and release the old one outside it.
	var previous func()
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		previous = h.release
		h.release = release
	})
	if previous != nil {
		previous()
	}
}

// Unpin releases the pinned self-reference, if any.
func (h *Handoff[S]) Unpin() {
	// Detach the pin under the lock and release it outside.
	var release func()
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		release = h.release
		h.release = nil
	})
	if release != nil {
		release()
	}
}
