// Package session_unlock holds the in-memory PIN unlock handoff shared by
// the provider Session trackers. SessionLock.tla in core/session models it.
package session_unlock

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/util/promise"
	"github.com/aperturerobotics/util/scrub"
)

// Handoff owns a provider Session tracker's PIN unlock state: the wait a
// locked tracker run blocks on, the running Session that LockSession locked,
// and the self-reference that keeps an unlocked Session mounted.
//
// S is the provider's running Session pointer; its zero value means none.
//
// Invariants:
//   - At most one Session is recorded as locked; ClearLocked forgets it only
//     when it still names the caller, so a stale run cannot clear a newer lock.
//   - MarkLocked arms a fresh wait, so a key delivered for one run never
//     satisfies the next, and scrubs any unconsumed key bytes held by the old wait.
//   - At most one pin is held; Pin releases the pin it replaces.
//   - Pin releases run outside the lock, because a release can drop the last
//     tracker reference and stop the run that would take it.
type Handoff[S comparable] struct {
	// mtx guards every field below.
	mtx sync.Mutex
	// wait resolves with the PIN-unlocked key for the next tracker run.
	wait *promise.PromiseContainer[[]byte]
	// pending tracks the slice currently stored in wait so MarkLocked or a
	// replacing delivery can scrub it if no caller consumed it.
	pending []byte
	// locked is the running Session LockSession locked, or zero.
	locked S
	// release drops the pinned self-reference, or is nil.
	release func()
}

// NewHandoff constructs a Handoff with an armed wait and no pin.
func NewHandoff[S comparable]() *Handoff[S] {
	return &Handoff[S]{wait: promise.NewPromiseContainer[[]byte]()}
}

// Await blocks until a key is delivered to the current wait or ctx ends.
// The caller owns the returned bytes and should scrub them.
func (h *Handoff[S]) Await(ctx context.Context) ([]byte, error) {
	// Read the wait under the lock, then block outside it.
	h.mtx.Lock()
	wait := h.wait
	h.mtx.Unlock()
	privPEM, err := wait.Await(ctx)
	if err != nil {
		return nil, err
	}

	// Copy the bytes under the lock so concurrent scrub/replacement cannot race
	// with the caller's ownership.
	h.mtx.Lock()
	out := slices.Clone(privPEM)
	if h.wait == wait {
		scrub.Scrub(h.pending)
		h.pending = nil
	}
	h.mtx.Unlock()
	return out, nil
}

// Offer resolves the current wait with a copy of privPEM, ignoring any locked
// Session. Use it to seed a tracker that has never run.
func (h *Handoff[S]) Offer(privPEM []byte) {
	// Resolve the wait with a copy the caller may scrub.
	h.mtx.Lock()
	scrub.Scrub(h.pending)
	copyBuf := slices.Clone(privPEM)
	h.pending = copyBuf
	h.wait.SetResult(copyBuf, nil)
	h.mtx.Unlock()
}

// Deliver hands a PIN-unlocked key to the tracker run waiting for it, or
// returns the running locked Session, which must install the key itself
// because it no longer awaits the wait.
func (h *Handoff[S]) Deliver(privPEM []byte) (S, bool) {
	// Prefer the running locked Session.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	var none S
	if h.locked != none {
		return h.locked, true
	}

	// Resolve the wait of the tracker's next run.
	scrub.Scrub(h.pending)
	copyBuf := slices.Clone(privPEM)
	h.pending = copyBuf
	h.wait.SetResult(copyBuf, nil)
	return none, false
}

// MarkLocked records s as the running Session LockSession locked and arms a
// fresh wait for the tracker's next run.
func (h *Handoff[S]) MarkLocked(s S) {
	// Swap the wait and record s under one guard, scrubbing any unconsumed key.
	h.mtx.Lock()
	scrub.Scrub(h.pending)
	h.pending = nil
	h.wait = promise.NewPromiseContainer[[]byte]()
	h.locked = s
	h.mtx.Unlock()
}

// ClearLocked forgets s as the locked Session once it unlocks or stops.
func (h *Handoff[S]) ClearLocked(s S) {
	// Clear the record only if it still names s.
	h.mtx.Lock()
	if h.locked == s {
		var none S
		h.locked = none
	}
	h.mtx.Unlock()
}

// Pin installs release as the pinned self-reference and releases the one it
// replaces.
func (h *Handoff[S]) Pin(release func()) {
	// Swap the pin under the lock and release the old one outside it.
	h.mtx.Lock()
	previous := h.release
	h.release = release
	h.mtx.Unlock()
	if previous != nil {
		previous()
	}
}

// Unpin releases the pinned self-reference, if any.
func (h *Handoff[S]) Unpin() {
	// Detach the pin under the lock and release it outside.
	h.mtx.Lock()
	release := h.release
	h.release = nil
	h.mtx.Unlock()
	if release != nil {
		release()
	}
}
