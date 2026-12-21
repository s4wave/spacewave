package kvtx

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// Free page reclaim pacing. Each slice aims to hold the writer for about
// reclaimSliceHold, the checkpointer's own bound: the job doubles the slice
// after a hold under half of it and halves it after one over it, between
// reclaimSliceMin and reclaimSliceMax pages. The cap bounds a slice that lands
// on cold pages, each moved page costing random reads of its parent and
// pointer map page, to well under a second. After each slice it rests at
// least reclaimSliceHold and as long as the slice held the writer, so it holds
// the writer at most half the time; while foreground writers queue, it rests
// again before the next slice.
const (
	reclaimSliceHold = 25 * time.Millisecond
	reclaimSliceMin  = 32
	reclaimSliceMax  = 1024
)

// freePageReclaim hands the pages the Volume's store keeps free back to the
// disk, a paced slice at a time, while its owner keeps it on. Nothing records
// it on disk: an open starts with it off. It stops by itself when a slice
// returns no page, because none stay free or the file cannot return them.
type freePageReclaim struct {
	// mtx guards the fields below against SetFreePageReclaim and Close.
	mtx sync.Mutex
	// cancel stops the running job, nil when none runs.
	cancel context.CancelFunc
	// done closes when the running job has stopped.
	done chan struct{}
	// closed records that Close stopped the job for good.
	closed bool
	// active is set while the started job runs, so the status reads it
	// without waiting on mtx, which a stop holds through a slice.
	active atomic.Bool
	// reclaimed counts the pages returned since the Volume opened.
	reclaimed atomic.Int64
	// free is the free page count the last slice read, -1 before one.
	free atomic.Int64
}

// SetFreePageReclaim turns on or off the return of the free pages of the
// Volume's store to the disk, as kvtx.FreePageStore describes. On, a
// background job returns them in slices paced as reclaimSliceHold describes
// until a slice returns none. Off, it stops the job and waits for its current
// slice. Either is a no-op when the job is already in that state. It refuses a
// Volume whose store cannot return pages, that opened read-only, or that is
// closing.
//
// Invariant: the job changes where the store's file keeps its pages, never a
// key or value: each slice is one write transaction of the store that commits
// all of its moves or none.
//
// Cost while on: per slice, one background writer turn moving at most the
// slice's pages, and a rest as long as the slice took. Off, nothing.
func (v *Volume) SetFreePageReclaim(on bool) error {
	// Reap a job that stopped on its own, and stop a running one when turned
	// off.
	r := &v.reclaim
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if !on || !r.runningLocked() {
		r.stopLocked()
	}
	if !on {
		return nil
	}

	// Start the job on a writable, open Volume whose store returns pages.
	st, ok := v.kvtxStore.(kvtx.FreePageStore)
	switch {
	case r.closed:
		return errors.New("free page reclaim: volume closed")
	case v.readOnly:
		return errors.New("free page reclaim: volume is read-only")
	case !ok:
		return errors.New("free page reclaim: the store cannot return free pages")
	case r.cancel != nil:
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.done = cancel, make(chan struct{})
	r.active.Store(true)
	go v.runFreePageReclaim(ctx, st, r.done)
	return nil
}

// FreePageReclaimStatus reports whether the free page reclaim is running, how
// many pages it returned since the Volume opened, and how many pages the last
// slice left free, -1 before the first slice.
func (v *Volume) FreePageReclaimStatus() (running bool, reclaimed, free int64) {
	r := &v.reclaim
	return r.active.Load(), r.reclaimed.Load(), r.free.Load()
}

// runningLocked reports whether a started job has not stopped. Holds mtx.
func (r *freePageReclaim) runningLocked() bool {
	if r.done == nil {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// stopLocked stops the started job, if any, and waits for it. Holds mtx.
func (r *freePageReclaim) stopLocked() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	<-r.done
	r.cancel, r.done = nil, nil
}

// closeFreePageReclaim stops the job for good, before Close closes the store.
func (v *Volume) closeFreePageReclaim() {
	// Refuse later starts and stop the running job under the lock.
	r := &v.reclaim
	r.mtx.Lock()
	defer r.mtx.Unlock()
	r.closed = true
	r.stopLocked()
}

// runFreePageReclaim returns st's free pages in paced slices as background
// writes until a slice returns none or ctx ends, and closes done when it
// stops. A failed slice stops the job and leaves the rest for the next time it
// is turned on.
func (v *Volume) runFreePageReclaim(ctx context.Context, st kvtx.FreePageStore, done chan struct{}) {
	// Mark the job stopped and signal done however it returns.
	r := &v.reclaim
	defer close(done)
	defer r.active.Store(false)

	// Run every slice as a background write, starting at the smallest size.
	ctx = block.WithBackground(ctx)
	pages := reclaimSliceMin
	for {
		// Return one slice.
		n, free, hold, err := st.ReclaimFreePages(ctx, pages)
		if err != nil {
			if ctx.Err() == nil && v.le != nil {
				v.le.WithError(err).Warn("returning free pages failed; turning the reclaim on again resumes")
			}
			return
		}
		r.reclaimed.Add(n)
		r.free.Store(free)
		if n == 0 {
			if v.le != nil {
				v.le.WithField("reclaimed", r.reclaimed.Load()).WithField("free", free).Info("returned the free pages")
			}
			return
		}

		// Size the next slice toward the hold, then rest as long as this one
		// held the writer, and again while foreground writers queue.
		switch {
		case hold < reclaimSliceHold/2 && pages < reclaimSliceMax:
			pages *= 2
		case hold > reclaimSliceHold && pages > reclaimSliceMin:
			pages /= 2
		}
		for rest := max(hold, reclaimSliceHold); ; rest = reclaimSliceHold {
			t := time.NewTimer(rest)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if !v.WritersWaiting() {
				break
			}
		}
	}
}
