package kvtx

import (
	"context"
	stderrors "errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// reclaimBusyRest is the rest after a punch slice a reader refused.
const reclaimBusyRest = time.Second

// reclaimSliceMin is the smallest slice the reclaim asks for, and its first.
const reclaimSliceMin = 32

// freePageReclaim hands the pages the Volume's store keeps free back to the
// disk, a slice at a time paced as kvtx.FreePageReclaimPace describes, while
// its owner keeps it on. Nothing records it on disk: an open starts with it
// off at the default pace. It punches first and, when the pace says so,
// vacuums after, and stops by itself when a slice of its last step returns no
// page.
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
	// punched counts the pages punched since the Volume opened, and busy the
	// punch slices refused.
	punched, busy atomic.Int64
	// reclaimed counts the pages cut off the file since the Volume opened.
	reclaimed atomic.Int64
	// free is the free page count the last slice read, -1 before one.
	free atomic.Int64
	// pace is the pace the job reads before each slice, nil for the default.
	pace atomic.Pointer[kvtx.FreePageReclaimPace]
	// slices counts the slices committed since the Volume opened.
	slices atomic.Int64
	// hold sums their writer hold in nanoseconds.
	hold atomic.Int64
	// lastHold is the last slice's writer hold in nanoseconds.
	lastHold atomic.Int64
	// lastPages is the page count the last slice asked to move.
	lastPages atomic.Int64
}

// SetFreePageReclaim turns on or off the return of the free pages of the
// Volume's store to the disk, as kvtx.FreePageStore describes. On, a
// background job returns them in slices paced as SetFreePageReclaimPace sets
// until a slice returns none. Off, it stops the job and waits for its current
// slice. Either is a no-op when the job is already in that state. It refuses a
// Volume whose store cannot return pages, that opened read-only, or that is
// closing.
//
// Invariant: the job changes where the store's file keeps its pages and which
// free pages hold disk blocks, never a key or value: a vacuum slice is one
// write transaction that commits all of its moves or none, and a punch slice
// touches only pages free in every state a reader or a crash can return to.
//
// Cost while on: per slice, one background writer turn over about the pace's
// MaxPages pages at most, and a rest of Rest times its hold. Off, nothing.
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

// SetFreePageReclaimPace sets the pace of the free page reclaim, which the
// running job takes up at its next slice, as kvtx.FreePageReclaimPace
// describes. It refuses an invalid pace. The Volume forgets the pace when it
// closes, so the owner sets it again after each open.
func (v *Volume) SetFreePageReclaimPace(pace kvtx.FreePageReclaimPace) error {
	if err := pace.Validate(); err != nil {
		return err
	}
	v.reclaim.pace.Store(&pace)
	return nil
}

// FreePageReclaimStatus reports the free page reclaim: whether it runs, the
// pages it returned and the slices it committed since the Volume opened, with
// their writer hold, and the free pages the last slice left, -1 before one.
func (v *Volume) FreePageReclaimStatus() kvtx.FreePageReclaimStats {
	r := &v.reclaim
	return kvtx.FreePageReclaimStats{
		Running:   r.active.Load(),
		Punched:   r.punched.Load(),
		Busy:      r.busy.Load(),
		Reclaimed: r.reclaimed.Load(),
		Free:      r.free.Load(),
		Slices:    r.slices.Load(),
		Hold:      time.Duration(r.hold.Load()),
		LastHold:  time.Duration(r.lastHold.Load()),
		LastPages: r.lastPages.Load(),
	}
}

// currentPace returns the pace the owner set, or the default.
func (r *freePageReclaim) currentPace() kvtx.FreePageReclaimPace {
	if p := r.pace.Load(); p != nil {
		return *p
	}
	return kvtx.DefaultFreePageReclaimPace()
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

// runFreePageReclaim punches st's free pages in paced slices as background
// writes until a slice returns none, then vacuums the same way while the pace
// says so, and closes done when it stops. A store that cannot punch goes on to
// the vacuum, and fails without one. A failed slice stops the job and leaves
// the rest for the next time it is turned on.
func (v *Volume) runFreePageReclaim(ctx context.Context, st kvtx.FreePageStore, done chan struct{}) {
	// Mark the job stopped and signal done however it returns.
	r := &v.reclaim
	defer close(done)
	defer r.active.Store(false)

	// Run every slice as a background write, starting at the smallest size.
	ctx = block.WithBackground(ctx)
	pages := reclaimSliceMin
	vacuuming := false
	for {
		// Return one slice at the current pace, within its page cap.
		pace := r.currentPace()
		pages = min(pages, pace.MaxPages)
		slice, returned := st.PunchFreePages, &r.punched
		if vacuuming {
			slice, returned = st.ReclaimFreePages, &r.reclaimed
		}
		n, free, hold, err := slice(ctx, pages)
		busy := errors.Is(err, kvtx.ErrFreePagesBusy)
		if !vacuuming && pace.Vacuum && errors.Is(err, stderrors.ErrUnsupported) {
			vacuuming = true
			continue
		}
		if err != nil && !busy {
			returned.Add(n)
			if ctx.Err() == nil && v.le != nil {
				v.le.WithError(err).Warn("returning free pages failed; turning the reclaim on again resumes")
			}
			return
		}
		if busy {
			r.busy.Add(1)
		} else {
			returned.Add(n)
			r.free.Store(free)
			r.slices.Add(1)
		}
		r.hold.Add(int64(hold))
		r.lastHold.Store(int64(hold))
		r.lastPages.Store(int64(pages))
		if n == 0 && !busy {
			if !vacuuming && pace.Vacuum {
				vacuuming, pages = true, reclaimSliceMin
				continue
			}
			if v.le != nil {
				v.le.WithField("punched", r.punched.Load()).WithField("reclaimed", r.reclaimed.Load()).WithField("free", free).Info("returned the free pages")
			}
			return
		}

		// Size the next slice toward the hold.
		switch {
		case hold < pace.Hold/2 && pages < pace.MaxPages:
			pages = min(pages*2, pace.MaxPages)
		case hold > pace.Hold && pages > reclaimSliceMin:
			pages = max(pages/2, reclaimSliceMin)
		}

		// Rest Rest times the hold, then, when yielding, again while
		// foreground writers queue. A refused slice rests longer, for the
		// reader to end.
		rest := time.Duration(float64(hold) * pace.Rest)
		if busy {
			rest = max(rest, reclaimBusyRest)
		}
		for {
			if rest > 0 {
				t := time.NewTimer(rest)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			} else if ctx.Err() != nil {
				return
			}
			if !pace.YieldToWriters || !v.WritersWaiting() {
				break
			}
			rest = pace.Hold
		}
	}
}
