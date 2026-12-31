package world_control

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// WatchLoop is a utility for building Controllers which bind to world state,
// running reconciliation loops until the world reaches a desired state.
type WatchLoop struct {
	// le is the logger.
	le *logrus.Entry
	// objectKey is the object to monitor, if any. When unset the loop
	// monitors what the handler reads.
	objectKey string
	// handler is the watch loop handler. Exactly one of handler and
	// changesHandler is set.
	handler WatchLoopHandler
	// changesHandler is the handler that also receives the World changes since
	// its last successful run, or nil when handler is set.
	changesHandler WatchLoopChangesHandler

	wake watchLoopWakeState
}

type watchLoopWakeState struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// waiter cancels the active world wait when one is registered.
	waiter *watchLoopWaiter
	// pending records a Wake call made while no world wait is registered.
	pending bool
}

type watchLoopWaiter struct {
	cancel context.CancelFunc
}

// WatchLoopHandler is the callback function for the WatchLoop.
//
// obj is borrowed for the duration of the call: the loop releases it before the
// next iteration. A handler that needs the object state afterwards acquires its
// own handle with world.WorldState.GetObject.
//
// The loop wakes for a change to what the handler read through world. A handler
// that uses a value someone else read from the World adds that value's reads
// with world.AddViewReads. The loop does not serve world.RerunAt.
//
// le may be nil
type WatchLoopHandler = func(
	ctx context.Context,
	le *logrus.Entry,
	world world.WorldState,
	obj world.ObjectState, // may be nil if not found or objkey is empty
	rootRef *bucket.ObjectRef, // may be nil if not found or objkey is empty
	objRev uint64, // may be nil if not found or objkey is empty
) (waitForChanges bool, err error)

// WatchLoopChangesHandler is a WatchLoopHandler that also receives the World
// changes since its previous run, so it can update what it derived instead of
// deriving it again.
//
// changes merges every change after the World seqno of the previous run, which
// returned no error, through the seqno of this run, or a little past it. It is
// nil when the loop cannot say: on the first run of an Execute call, after a
// run that returned an error, and when the World's change feed is unavailable,
// does not reach back that far, or reports more changes than it merges. A
// handler treats nil as "derive everything again". A non-nil ChangeSet is known
// and never Unknown, and is empty when the run follows only a Wake. The handler
// must not modify changes, which the change feed shares. The loop may include
// changes the handler's previous run already observed, so apply each change by
// reading the World's current state for what it names, not by its polarity.
//
// Every other argument is as for WatchLoopHandler.
type WatchLoopChangesHandler = func(
	ctx context.Context,
	le *logrus.Entry,
	world world.WorldState,
	obj world.ObjectState, // may be nil if not found or objkey is empty
	rootRef *bucket.ObjectRef, // may be nil if not found or objkey is empty
	objRev uint64, // may be nil if not found or objkey is empty
	changes *world.ChangeSet, // nil when unknown
) (waitForChanges bool, err error)

const (
	// changesMergeLimit bounds the keys and quads the loop merges into the
	// ChangeSet it gives a WatchLoopChangesHandler. A longer change history is
	// reported as unknown, so a handler derives its state again.
	changesMergeLimit = 4096
	// changesWaitTimeout bounds the wait for the change feed to reach the seqno
	// of a run. A feed that does not report the seqno in time is treated as
	// unavailable, so a handler derives its state again.
	changesWaitTimeout = 10 * time.Second
)

// NewWatchLoop constructs a new Control Loop which looks up an Engine on the
// Bus and calls the Callback when the state changes.
//
// objectKey may be empty
// le may be nil
func NewWatchLoop(
	le *logrus.Entry,
	objectKey string,
	handler WatchLoopHandler,
) *WatchLoop {
	return &WatchLoop{
		le:        le,
		objectKey: objectKey,
		handler:   handler,
	}
}

// NewWatchLoopWithChanges is NewWatchLoop for a handler that also receives the
// World changes since its previous run. Loops built with NewWatchLoop do not
// read the change feed.
//
// objectKey may be empty
// le may be nil
func NewWatchLoopWithChanges(
	le *logrus.Entry,
	objectKey string,
	handler WatchLoopChangesHandler,
) *WatchLoop {
	return &WatchLoop{
		le:             le,
		objectKey:      objectKey,
		changesHandler: handler,
	}
}

// NewBusWatchLoop constructs a new BusEngine which attaches to an engine
// running on a controller bus.
func NewBusWatchLoop(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	engineID string, write bool,
	objectKey string, handler WatchLoopHandler,
) (*WatchLoop, *world.BusEngine, world.WorldState) {
	busEngine := world.NewBusEngine(ctx, b, engineID)
	ws := world.NewEngineWorldState(busEngine, true)
	return NewWatchLoop(le, objectKey, handler), busEngine, ws
}

// ExecuteBusWatchLoop executes an existing WatchLoop with a Bus engine.
func ExecuteBusWatchLoop(
	ctx context.Context,
	b bus.Bus,
	engineID string, write bool,
	objLoop *WatchLoop,
) error {
	// Run the watch loop against the bus engine and preserve cancellation.
	busEngine := world.NewBusEngine(ctx, b, engineID)
	ws := world.NewEngineWorldState(busEngine, true)
	err := objLoop.Execute(ctx, ws)
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return err
}

// Wake forces the control loop to re-process the latest object state.
func (c *WatchLoop) Wake() {
	c.wake.Wake()
}

// Wake cancels the registered world wait, or records a pending wake when no
// wait is registered.
func (w *watchLoopWakeState) Wake() {
	w.mtx.Lock()
	if waiter := w.waiter; waiter != nil {
		waiter.cancel()
		w.waiter = nil
		w.mtx.Unlock()
		return
	}
	w.pending = true
	w.mtx.Unlock()
}

// beginWait registers a cancellable world wait, or reports a skipped wait when
// a pending wake already arrived. The returned finish function unregisters.
func (w *watchLoopWakeState) beginWait(ctx context.Context) (context.Context, func(), bool) {
	// Consume a pending wake before registering a new World wait.
	waitCtx, cancel := context.WithCancel(ctx)
	w.mtx.Lock()
	if w.pending {
		w.pending = false
		w.mtx.Unlock()
		cancel()
		return waitCtx, func() {}, true
	}

	// Register the active World wait and provide its cleanup callback.
	waiter := &watchLoopWaiter{cancel: cancel}
	w.waiter = waiter
	w.mtx.Unlock()
	return waitCtx, func() {
		cancel()
		w.mtx.Lock()
		if w.waiter == waiter {
			w.waiter = nil
		}
		w.mtx.Unlock()
	}, false
}

// Execute runs the ControlLoop execution loop.
func (c *WatchLoop) Execute(ctx context.Context, ws world.WorldState) error {
	// Do nothing without a handler.
	if c == nil || (c.handler == nil && c.changesHandler == nil) {
		return nil
	}

	// Each call starts with no previous run, so a handler that kept state
	// across calls derives it again. The slot remembers the head each run
	// read, so a World replaced at the same seqno runs the handler again.
	var since watchLoopSince
	slot := &world.WatchSlot{}
	defer slot.Close()

	// Run iterations until one ends the loop.
	for {
		done, err := c.executeOnce(ctx, ws, slot, &since)
		if done {
			return err
		}
	}
}

// executeOnce runs one iteration: it reads the watched object, calls the
// handler, then waits for a change to what the iteration read. done reports
// that the loop is finished and Execute should return err.
//
// The object-state handle lives for exactly one iteration. A remote world state
// allocates a server-side resource per GetObject, so a loop that watches a
// long-running object would otherwise accumulate one handle per revision for as
// long as it runs.
func (c *WatchLoop) executeOnce(ctx context.Context, ws world.WorldState, slot *world.WatchSlot, since *watchLoopSince) (bool, error) {
	// Stop once the loop is canceled.
	if ctx.Err() != nil {
		return true, context.Canceled
	}

	// Record the World sequence number the handler observes.
	seqno, err := slot.ObserveSeqno(ctx, ws)
	if err != nil {
		return true, err
	}
	root := slot.Observed().Root

	// Merge the changes since the previous successful run for a handler that
	// asks for them, before the handler reads anything.
	var changes *world.ChangeSet
	if c.changesHandler != nil {
		changes = since.changesThrough(ctx, ws, seqno, root)
		if ctx.Err() != nil {
			return true, context.Canceled
		}
	}

	// Track every read of this iteration, the watched object's record
	// included, so the wait below wakes for a change to the object or to
	// anything the handler read, such as the object's relationships. A quad
	// change does not move the revision of the objects the quad references.
	reads := world.NewReadSet()
	handlerWs := reads.Track(ws)

	// Look up the watched object, if any, for this iteration.
	var objState world.ObjectState
	var objFound bool
	if c.objectKey != "" {
		objState, objFound, err = handlerWs.GetObject(ctx, c.objectKey)
		defer world.ReleaseObjectState(objState)
		if err != nil {
			return true, err
		}
	}

	// Read the object's root and revision, or pass no object when it is absent.
	var rootRef *bucket.ObjectRef
	var rev uint64
	if objFound {
		rootRef, rev, err = objState.GetRootRef(ctx)
		if err != nil {
			return true, err
		}
		if c.le != nil {
			c.le.
				WithField("object-key", c.objectKey).
				Debugf("object found at rev %d", rev)
		}
	} else {
		objState = nil
	}

	// Run the handler. An unhandled operation waits for the next change, and
	// any other error is logged unless it reflects cancellation. The handler's
	// context collects the finished read sets it adds with AddViewReads.
	var waitForChanges bool
	handlerCtx, finishReads := world.WithViewReads(ctx, reads)
	if c.changesHandler != nil {
		waitForChanges, err = c.changesHandler(
			handlerCtx, c.le,
			handlerWs, objState,
			rootRef, rev,
			changes,
		)
		since.record(seqno, root, err)
	} else {
		waitForChanges, err = c.handler(
			handlerCtx, c.le,
			handlerWs, objState,
			rootRef, rev,
		)
	}
	_ = finishReads()
	switch {
	case errors.Is(err, world.ErrUnhandledOp):
		if c.le != nil {
			c.le.Debug("handler skipped unhandled operation")
		}
		waitForChanges = true
		err = nil
	case world.IsSuperseded(err):
		// A superseded write runs again after the next change to what the
		// iteration read. Another writer that moved the head changed the
		// seqno, so the wait returns at once. A no-op built on a
		// provisional head is superseded only after that head's refusal
		// reverted what the handler read.
		if c.le != nil {
			c.le.WithError(err).Debug("handler write superseded, running again after the next change")
		}
		waitForChanges = true
		err = nil
	}
	if err != nil && c.le != nil &&
		(ctx.Err() == nil || !errors.Is(err, context.Canceled)) {
		le := c.le.WithError(err)
		if c.objectKey != "" {
			le = le.WithField("object-key", c.objectKey)
		}
		le.
			WithField("world-seqno", seqno).
			WithField("wait-for-changes", waitForChanges).
			Warn("handler returned error")
	}
	if !waitForChanges {
		return true, err
	}

	// Begin the wait, unless a wake arrived during the iteration.
	wakeCtx, finishWake, skipWait := c.wake.beginWait(ctx)
	if skipWait {
		return false, nil
	}

	// Wait for a change to the watched object, its creation or deletion, or
	// to anything else the handler read.
	_, err = reads.WaitChange(world.WithWatchSlot(wakeCtx, slot), ws, seqno)
	finishWake()

	// Wake cancels the wait context. Storage snapshot initialization may wrap
	// that cancellation (for example while reading the World root), but it is
	// still a request to reconcile again, not a terminal controller failure.
	if err != nil && !errors.Is(err, context.Canceled) {
		return true, err
	}
	return false, nil
}
