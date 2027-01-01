package repofs

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/aperturerobotics/util/routine"
	"github.com/s4wave/spacewave/db/bucket"
	git_unixfs "github.com/s4wave/spacewave/db/git/unixfs"
	"github.com/s4wave/spacewave/db/world"
)

// objectWatch calls registered callbacks when a world object changes.
type objectWatch struct {
	// ctx is the lifecycle context of the watch.
	ctx context.Context
	// cancel stops the watch.
	cancel context.CancelFunc
	// ws is the World state holding obj.
	ws world.WorldState
	// obj is the watched object.
	obj world.ObjectState
	// routine waits for object changes while a callback is registered.
	routine *routine.RoutineContainer

	// mtx guards the fields below.
	mtx sync.Mutex
	// cbs holds the callbacks by registration order.
	cbs map[uint64]func()
	// nextID is the key of the next callback.
	nextID uint64
	// base is the root the next first callback starts watching from, or nil
	// for the root at its registration.
	base *world.ObjectRootRef
	// closed means the watch has stopped and obj may be released.
	closed bool
}

// newObjectWatch builds an idle watch of obj in ws. The caller keeps ownership of
// obj and releases it after close.
func newObjectWatch(ctx context.Context, ws world.WorldState, obj world.ObjectState) *objectWatch {
	// Keep the watch within its explicit close lifecycle.
	watchCtx, cancel := context.WithCancel(ctx)
	watchRoutine := routine.NewRoutineContainer()
	watchRoutine.SetContext(watchCtx, false)

	// The first callback starts the watch.
	return &objectWatch{ctx: watchCtx, cancel: cancel, ws: ws, obj: obj, routine: watchRoutine}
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

// setBase makes the first callback registered later report every change after
// the object had root at rev, as in a snapshot the caller has read.
func (w *objectWatch) setBase(root *bucket.ObjectRef, rev uint64) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if len(w.cbs) == 0 {
		w.base = &world.ObjectRootRef{ObjectKey: w.obj.GetKey(), RootRef: root, Rev: rev, Exists: true}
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
	startWatch, seen := len(w.cbs) == 1, w.base
	w.base = nil
	w.mtx.Unlock()

	// The first subscriber starts change tracking.
	if startWatch {
		if seen == nil {
			var err error
			seen, err = world.GetObjectRoot(w.ctx, w.ws, w.obj.GetKey())
			if err != nil {
				w.mtx.Lock()
				delete(w.cbs, id)
				w.mtx.Unlock()
				cb()
				return func() {}
			}
		}
		w.routine.SetRoutine(func(ctx context.Context) error { return w.watchChanges(ctx, seen) })
	}

	// The final unsubscribe stops change tracking.
	return func() {
		// Remove this subscriber and detect when it was the final one.
		w.mtx.Lock()
		delete(w.cbs, id)
		stopWatch := len(w.cbs) == 0
		w.mtx.Unlock()
		if stopWatch {
			w.routine.SetRoutine(nil)
		}
	}
}

// watchChanges calls the callbacks each time the object differs from the root
// last seen, also when it is deleted or created again.
func (w *objectWatch) watchChanges(ctx context.Context, seen *world.ObjectRootRef) error {
	for {
		// Wait for a change, and read the root the next wait starts from.
		err := world.WaitObjectChange(ctx, w.ws, seen)
		if err == nil {
			seen, err = world.GetObjectRoot(ctx, w.ws, seen.ObjectKey)
		}

		// A failed watch invalidates its snapshots unless close canceled it.
		if err != nil {
			if ctx.Err() == nil {
				w.callChangeCbs()
			}
			return nil
		}

		// Publish invalidation before waiting for a later change.
		w.callChangeCbs()
	}
}

// callChangeCbs invalidates older cursors before notifying newer descendants.
func (w *objectWatch) callChangeCbs() {
	// Snapshot callbacks in registration order. Map order can notify a child
	// while its cached parent still exposes the previous repository snapshot.
	w.mtx.Lock()
	cbs := make([]func(), 0, len(w.cbs))
	for _, id := range slices.Sorted(maps.Keys(w.cbs)) {
		cbs = append(cbs, w.cbs[id])
	}
	w.mtx.Unlock()

	// Callbacks may unsubscribe or close the watch, so run outside the lock.
	for _, cb := range cbs {
		cb()
	}
}

// _ is a type assertion
var _ git_unixfs.DotGitFSCursorChangeSource = (*objectWatch)(nil)
