package world

import (
	"context"
	"sync"
)

// WatchSlot keeps one watcher's change feed subscription across the
// WatchIndexedChanges calls made, one at a time, with a context that carries
// it. A view's reruns make such calls, each declaring nearly the same reads, so
// a feed that keeps the subscription diffs its index entry instead of removing
// and adding every name on each rerun. A feed that does not know the slot
// ignores it.
type WatchSlot struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// busy is set while a call holds the slot.
	busy bool
	// closed is set once Close ran. A call returning after it releases what
	// it kept.
	closed bool
	// held is the kept subscription, or nil.
	held WatchSlotHolder
	// covered is the seqno the last call that put the slot back covered.
	covered uint64
	// observing is set while ObserveSeqno runs, when an Engine reports the
	// head it answers for.
	observing bool
	// observed is the head the watcher last read or was told of, or zero.
	observed Head
}

// WatchSlotHolder is a subscription a change feed keeps in a WatchSlot.
type WatchSlotHolder interface {
	// ReleaseWatch ends the subscription.
	ReleaseWatch()
}

// watchSlotKey is the context key of a WatchSlot.
type watchSlotKey struct{}

// WithWatchSlot returns ctx carrying slot for the change feed calls made
// with it.
func WithWatchSlot(ctx context.Context, slot *WatchSlot) context.Context {
	return context.WithValue(ctx, watchSlotKey{}, slot)
}

// WatchSlotFromContext returns the WatchSlot ctx carries, or nil.
func WatchSlotFromContext(ctx context.Context) *WatchSlot {
	slot, _ := ctx.Value(watchSlotKey{}).(*WatchSlot)
	return slot
}

// ObserveSeqno returns the seqno of w and remembers the head that has it, when
// w is an Engine that knows the slot. A seqno alone does not name a head: a
// World that is replaced can hold other contents at the same seqno. A change
// feed call made with the slot after that seqno starts from the remembered
// head, so it reports a replacement that landed after ObserveSeqno.
func (s *WatchSlot) ObserveSeqno(ctx context.Context, w WorldWaitSeqno) (uint64, error) {
	// Accept one head while the seqno is read.
	s.mtx.Lock()
	s.observing, s.observed = true, Head{}
	s.mtx.Unlock()
	defer func() {
		s.mtx.Lock()
		s.observing = false
		s.mtx.Unlock()
	}()
	return w.GetSeqno(WithWatchSlot(ctx, s))
}

// NoteHead records the head an Engine answers GetSeqno for. It does nothing
// outside ObserveSeqno, so other reads of the seqno leave the slot alone.
func (s *WatchSlot) NoteHead(head Head) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.observing {
		s.observed = head
	}
}

// Observed returns the head the watcher last read or was told of. Its Root is
// nil when no Engine reported one, or without a slot.
func (s *WatchSlot) Observed() Head {
	if s == nil {
		return Head{}
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.observed
}

// Take claims the slot for one call and returns the subscription it kept,
// which may be nil. ok is false when another call holds the slot or it is
// closed. The caller then subscribes on its own.
func (s *WatchSlot) Take() (held WatchSlotHolder, ok bool) {
	// Claim the kept subscription for one caller.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.busy || s.closed {
		return nil, false
	}
	s.busy = true
	held, s.held = s.held, nil
	return held, true
}

// Put ends the call that took the slot and keeps held, which may be nil, for
// the next call. covered is the head through which the call reported every
// change its interest accepts, or zero when it cannot say. A caller that starts
// its next call after the head's seqno misses none of them. After Close it
// releases held instead.
func (s *WatchSlot) Put(held WatchSlotHolder, covered Head) {
	// Return the subscription unless the slot has already closed.
	s.mtx.Lock()
	s.busy = false
	s.covered = covered.Seqno
	if !covered.Root.GetEmpty() {
		s.observed = covered
	}
	if !s.closed {
		s.held = held
		held = nil
	}
	s.mtx.Unlock()
	if held != nil {
		held.ReleaseWatch()
	}
}

// Covered returns the seqno the last call that put the slot back covered, or
// 0 when no call reported one.
func (s *WatchSlot) Covered() uint64 {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.covered
}

// Close releases the kept subscription, and any a running call puts back.
func (s *WatchSlot) Close() {
	// Detach the kept subscription before releasing it unlocked.
	s.mtx.Lock()
	s.closed = true
	held := s.held
	s.held = nil
	s.mtx.Unlock()
	if held != nil {
		held.ReleaseWatch()
	}
}
