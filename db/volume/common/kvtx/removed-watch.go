package kvtx

import (
	"sync"

	"github.com/s4wave/spacewave/db/block"
)

// removedWatchers holds the functions WatchRemoved registered.
type removedWatchers struct {
	// mtx guards fns and next.
	mtx sync.Mutex
	// fns are the registered functions by registration number.
	fns map[uint64]func([]*block.BlockRef)
	// next is the next registration number.
	next uint64
}

// WatchRemoved calls fn with the blocks each committed transaction removed,
// after the commit and on the committing goroutine, so fn must not block or
// call back into the Volume. A removal is a block the collector freed or one
// RmBlock evicted, which the collector may still track. A discarded
// transaction reports nothing. Returns a function that ends the watch.
func (v *Volume) WatchRemoved(fn func([]*block.BlockRef)) func() {
	// Register fn under a fresh id, and release that id on return.
	w := &v.removedWatch
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if w.fns == nil {
		w.fns = make(map[uint64]func([]*block.BlockRef))
	}
	id := w.next
	w.next++
	w.fns[id] = fn
	return func() {
		w.mtx.Lock()
		delete(w.fns, id)
		w.mtx.Unlock()
	}
}

// notify calls each watcher with refs, which it must not change.
func (w *removedWatchers) notify(refs []*block.BlockRef) {
	if len(refs) == 0 {
		return
	}
	w.mtx.Lock()
	defer w.mtx.Unlock()
	for _, fn := range w.fns {
		fn(refs)
	}
}
