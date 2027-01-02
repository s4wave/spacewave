package repofs

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/aperturerobotics/util/routine"
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	"github.com/s4wave/spacewave/db/world"
)

// objectWatch calls registered callbacks when a world object changes.
type objectWatch struct {
	// ctx is the lifecycle context of the watch.
	ctx context.Context
	// cancel stops the watch.
	cancel context.CancelFunc
	// obj is the watched object.
	obj world.ObjectState
	// routine waits for object revisions while a callback is registered.
	routine *routine.RoutineContainer

	// mtx guards the fields below.
	mtx sync.Mutex
	// cbs holds the callbacks by registration order.
	cbs map[uint64]func()
	// nextID is the key of the next callback.
	nextID uint64
	// baseRev is the revision the next first callback starts watching from,
	// or zero for the revision at its registration.
	baseRev uint64
	// closed means the watch has stopped and obj may be released.
	closed bool
}

// newObjectWatch builds an idle watch of obj. The caller keeps ownership of
// obj and releases it after close.
func newObjectWatch(ctx context.Context, obj world.ObjectState) *objectWatch {
	// Keep the watch within its explicit close lifecycle.
	watchCtx, cancel := context.WithCancel(ctx)
	watchRoutine := routine.NewRoutineContainer()
	watchRoutine.SetContext(watchCtx, false)

	// The first callback starts the watch.
	return &objectWatch{ctx: watchCtx, cancel: cancel, obj: obj, routine: watchRoutine}
}

// close stops the watch. Later registrations do nothing.
func (w *objectWatch) close() {
	// Refuse new callbacks before the owner releases the object.
	w.mtx.Lock()
	w.closed = true
	w.mtx.Unlock()

	// Stop the watch.
	w.routine.ClearContext()
	w.cancel()
}

// setBaseRev makes the first callback registered later report every change
// after rev, which is the revision of a snapshot the caller has read.
func (w *objectWatch) setBaseRev(rev uint64) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if len(w.cbs) == 0 {
		w.baseRev = rev
	}
}

// AddDotGitChangeCb registers a callback for changes to the object.
// Callbacks run in registration order, invalidating parents before descendants.
// A closed watch never calls cb.
func (w *objectWatch) AddDotGitChangeCb(cb func()) func() {
	// A nil callback needs no watcher registration.
	if cb == nil {
		return func() {}
	}

	// The object of a closed watch may be released already.
	w.mtx.Lock()
	if w.closed {
		w.mtx.Unlock()
		return func() {}
	}

	// Retain the callback and detect the first active subscriber.
	w.nextID++
	id := w.nextID
	if w.cbs == nil {
		w.cbs = make(map[uint64]func())
	}
	w.cbs[id] = cb
	startWatch, rev := len(w.cbs) == 1, w.baseRev
	w.baseRev = 0
	w.mtx.Unlock()

	// The first subscriber starts revision tracking.
	if startWatch {
		if rev == 0 {
			var err error
			_, rev, err = w.obj.GetRootRef(w.ctx)
			if err != nil {
				// Nothing will watch for the callbacks that joined meanwhile either, so
				// invalidate and drop them all.
				cbs := w.takeChangeCbs()
				for _, cb := range cbs {
					cb()
				}
				return func() {}
			}
		}
		w.routine.SetRoutine(func(ctx context.Context) error { return w.watchChanges(ctx, rev) })
	}

	// The final unsubscribe stops revision tracking.
	return func() {
		// Remove this subscriber, and stop the watch with the final one. Stopping
		// under the lock keeps it from ending the watch of a callback that
		// registers next.
		w.mtx.Lock()
		defer w.mtx.Unlock()
		delete(w.cbs, id)
		if len(w.cbs) == 0 {
			w.routine.SetRoutine(nil)
		}
	}
}

// watchChanges calls the callbacks each time the object advances past rev.
func (w *objectWatch) watchChanges(ctx context.Context, rev uint64) error {
	for {
		// A failed watch invalidates its snapshots unless close canceled it.
		nextRev, err := w.obj.WaitRev(ctx, rev+1, false)
		if err != nil {
			if ctx.Err() == nil {
				w.callChangeCbs()
			}
			return nil
		}

		// Publish invalidation before waiting for a later revision.
		rev = nextRev
		w.callChangeCbs()
	}
}

// callChangeCbs invalidates older cursors before notifying newer descendants.
func (w *objectWatch) callChangeCbs() {
	// Snapshot callbacks in registration order. Map order can notify a child
	// while its cached parent still exposes the previous repository snapshot.
	w.mtx.Lock()
	cbs := w.sortedCbs()
	w.mtx.Unlock()

	// Callbacks may unsubscribe or close the watch, so run outside the lock.
	for _, cb := range cbs {
		cb()
	}
}

// takeChangeCbs removes every callback and returns them in registration order.
func (w *objectWatch) takeChangeCbs() []func() {
	// Empty the set under the lock, so a later callback starts a watch.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	cbs := w.sortedCbs()
	clear(w.cbs)
	return cbs
}

// sortedCbs returns the callbacks in registration order. The caller holds mtx.
func (w *objectWatch) sortedCbs() []func() {
	// Registration assigns ascending ids.
	cbs := make([]func(), 0, len(w.cbs))
	for _, id := range slices.Sorted(maps.Keys(w.cbs)) {
		cbs = append(cbs, w.cbs[id])
	}
	return cbs
}

// _ is a type assertion
var _ git_unixfs.DotGitFSCursorChangeSource = (*objectWatch)(nil)
