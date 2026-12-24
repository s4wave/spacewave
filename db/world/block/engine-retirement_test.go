package world_block

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/coord"
	coord_inmem "github.com/s4wave/spacewave/db/coord/inmem"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

func TestEngineRootPublicationUnlocksBeforeReadTransactionDrain(t *testing.T) {
	// Bound the root publication test.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	// Open the retirement testbed.
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Build the empty root cursor.
	base, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Release()

	// Open the engine on the test root, signaling when a commit reaches its
	// Authority.
	commitEntered := make(chan struct{})
	authority := &hookAuthority{
		Authority: newTestAuthority(t, le, base, "world:retirement"),
		admit: func(context.Context, world.Candidate) error {
			close(commitEntered)
			return nil
		},
	}
	engine, err := NewEngine(ctx, le, base, world_mock.LookupMockOp, authority, false)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	// Create an object in the pending writer.
	writer, err := engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Discard()
	{
		createdObject, err := writer.CreateObject(ctx, "retirement/deadlock", nil)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Hold the old read transaction across publication.
	locked := engine.bcast.Lock()
	oldRead := engine.head.readTx
	locked.Unlock()
	if oldRead == nil {
		t.Fatal("engine has no shared read transaction")
	}
	holdRead, err := oldRead.rmtx.Lock(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	readHeld := true
	defer func() {
		if readHeld {
			holdRead()
		}
	}()

	// Commit the writer while the old reader is held.
	commitDone := make(chan error, 1)
	go func() {
		_, err := writer.CommitBlockTransaction(ctx)
		commitDone <- err
	}()

	// Wait for root publication to begin.
	select {
	case <-commitEntered:
	case <-ctx.Done():
		t.Fatalf("commit did not reach root publication: %v", ctx.Err())
	}

	// Read the published root from another goroutine.
	reentered := make(chan struct{})
	go func() {
		engine.GetRootRef()
		close(reentered)
	}()

	// Require root access to finish before the old reader drains.
	var reentryErr error
	select {
	case <-reentered:
	case <-time.After(500 * time.Millisecond):
		reentryErr = context.DeadlineExceeded
	}

	// Release the old reader and check the commit result.
	readHeld = false
	holdRead()
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	if reentryErr != nil {
		t.Fatal("root publication held Engine.bcast while draining the old read transaction")
	}
}

func TestEngineConcurrentCloseWaitsForFinalBroadcast(t *testing.T) {
	// Open an engine with a bounded close context.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	engine := newRetirementTestEngine(t, ctx, nil)

	// Remove the head before Close so final baseRoot publication is the only
	// broadcast that can release concurrent Close waiters.
	locked := engine.bcast.Lock()
	retirement := engine.beginRetirementLocked(engineRetirement{head: engine.head})
	engine.head = nil
	locked.Unlock()
	engine.drainRetirement(ctx, retirement)

	// Queue every closer behind one held guard. The first closer releases the
	// guard before baseRoot release, allowing the rest to subscribe to completion.
	locked = engine.bcast.Lock()
	const closers = 16
	start := make(chan struct{})
	ready := make(chan struct{}, closers)
	done := make(chan error, closers)
	for range closers {
		go func() {
			ready <- struct{}{}
			<-start
			done <- engine.Close()
		}()
	}
	for range closers {
		<-ready
	}
	close(start)

	// Let the queued closers subscribe before releasing the guard.
	for range 100 {
		runtime.Gosched()
	}
	locked.Unlock()

	// Require every closer to observe completion.
	for i := range closers {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Close %d: %v", i+1, err)
			}
		case <-ctx.Done():
			t.Fatalf("Close %d missed final broadcast: %v", i+1, ctx.Err())
		}
	}
}

func TestEngineHeadPublishesRootAndReadTransactionTogether(t *testing.T) {
	ctx := t.Context()
	engine := newRetirementTestEngine(t, ctx, nil)

	for i := range 8 {
		writer, err := engine.NewBlockEngineTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		{
			createdObject, err := writer.CreateObject(ctx, "retirement/head/"+strconv.Itoa(i), nil)
			world.ReleaseObjectState(createdObject)
			if err != nil {
				writer.Discard()
				t.Fatal(err)
			}
		}
		if _, err := writer.CommitBlockTransaction(ctx); err != nil {
			writer.Discard()
			t.Fatal(err)
		}

		locked := engine.bcast.Lock()
		head := engine.head
		if head == nil || head.root == nil || head.readTx == nil {
			locked.Unlock()
			t.Fatal("published an incomplete engine head")
		}
		rootRef := head.root.GetRef().GetRootRef()
		readRef := head.readTx.state.GetRootRef()
		paired := readRef.EqualsRef(rootRef)
		locked.Unlock()
		if !paired {
			t.Fatalf("published mixed root and read transaction after commit %d", i)
		}
	}
}

func TestEngineCloseDrainsCoordinatorSnapshot(t *testing.T) {
	// Open an engine with coordinated snapshots.
	ctx := t.Context()
	coordinator := coord_inmem.NewCoordinator()
	engine := newRetirementTestEngine(t, ctx, coordinator)

	// Require the read snapshot to register with the engine.
	snapshot, err := engine.NewBlockEngineTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	locked := engine.bcast.Lock()
	registered := len(engine.snapshotTxs)
	readTx := snapshot.readTx.Load()
	locked.Unlock()
	if registered != 1 {
		t.Fatalf("coordinator snapshot registrations = %d, want 1", registered)
	}

	// Close the engine and require the snapshot to be drained.
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if !snapshot.rel.Load() {
		t.Fatal("coordinator snapshot remained active after Engine.Close")
	}
	if readTx == nil || !readTx.state.discarded.Load() {
		t.Fatal("coordinator read transaction was not drained by Engine.Close")
	}
	{
		objectState, _, err := snapshot.GetObject(ctx, "after-close")
		world.ReleaseObjectState(objectState)
		if !errors.Is(err, tx.ErrDiscarded) {
			t.Fatalf("coordinator snapshot operation after Close = %v, want %v", err, tx.ErrDiscarded)
		}
	}
	locked = engine.bcast.Lock()
	registered = len(engine.snapshotTxs)
	locked.Unlock()
	if registered != 0 {
		t.Fatalf("coordinator snapshot registrations after Close = %d, want 0", registered)
	}
}

func TestEngineWriterLockReleasesAfterTransactionDrain(t *testing.T) {
	// Open an engine with a bounded writer context.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	engine := newRetirementTestEngine(t, ctx, nil)

	// Hold the first writer transaction against discard.
	first, err := engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	holdWrite, err := first.writeTx.rmtx.Lock(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	writeHeld := true
	defer func() {
		if writeHeld {
			holdWrite()
		}
	}()

	// Discard the first writer and wait for it to detach.
	discardDone := make(chan struct{})
	go func() {
		first.Discard()
		close(discardDone)
	}()
	for {
		locked := engine.bcast.Lock()
		detached := engine.writeTx == nil
		locked.Unlock()
		if detached {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("first writer did not detach: %v", ctx.Err())
		default:
			runtime.Gosched()
		}
	}

	// Require the successor writer to wait for transaction drain.
	type writerResult struct {
		tx  *EngineTx
		err error
	}
	secondDone := make(chan writerResult, 1)
	go func() {
		second, err := engine.NewBlockEngineTransaction(ctx, true)
		secondDone <- writerResult{tx: second, err: err}
	}()
	select {
	case result := <-secondDone:
		if result.tx != nil {
			result.tx.Discard()
		}
		t.Fatalf("successor writer acquired before old transaction drain: %v", result.err)
	case <-time.After(100 * time.Millisecond):
	}

	// Release the first writer and require the successor to proceed.
	writeHeld = false
	holdWrite()
	select {
	case <-discardDone:
	case <-ctx.Done():
		t.Fatalf("first writer did not finish discard: %v", ctx.Err())
	}
	select {
	case result := <-secondDone:
		if result.err != nil {
			t.Fatal(result.err)
		}
		result.tx.Discard()
	case <-ctx.Done():
		t.Fatalf("successor writer did not acquire after old transaction drain: %v", ctx.Err())
	}
}

func TestCoordinatorSnapshotDeregistersOnDiscard(t *testing.T) {
	ctx := t.Context()
	engine := newRetirementTestEngine(t, ctx, coord_inmem.NewCoordinator())

	for i := range 8 {
		snapshot, err := engine.NewBlockEngineTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		snapshot.Discard()
		locked := engine.bcast.Lock()
		registered := len(engine.snapshotTxs)
		locked.Unlock()
		if registered != 0 {
			t.Fatalf("coordinator snapshot registrations after discard %d = %d, want 0", i, registered)
		}
	}
}

func TestEngineReleasesCoordinatorLeaseAndWriterLockAfterUnlock(t *testing.T) {
	// Open an engine whose lease checks the engine lock.
	ctx := t.Context()
	var engine *Engine
	checking := &lockCheckingCoordinator{
		Coordinator: coord_inmem.NewCoordinator(),
		engine:      func() *Engine { return engine },
	}
	engine = newRetirementTestEngine(t, ctx, checking)

	// Record whether writer cleanup holds the engine lock.
	writer, err := engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	locked := engine.bcast.Lock()
	releaseWriter := engine.writeTxRel
	engine.writeTxRel = func() {
		checking.writerReleaseUnderEngine = callerHoldsEngineLock(engine)
		releaseWriter()
	}
	locked.Unlock()

	// Discard the writer and require cleanup outside the engine lock.
	writer.Discard()
	if !checking.leaseReleased {
		t.Fatal("coordinator lease was not released")
	}
	if checking.leaseReleaseUnderEngine {
		t.Fatal("coordinator lease was released while Engine.bcast was held")
	}
	if checking.writerReleaseUnderEngine {
		t.Fatal("writer lock was released while Engine.bcast was held")
	}
}

func TestEngineCloseWaitsForPublishedCommitCleanup(t *testing.T) {
	// Create a pending write with blocked publication.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	coordinator := &blockingPublishCoordinator{
		Coordinator: coord_inmem.NewCoordinator(),
		entered:     make(chan struct{}),
		proceed:     make(chan struct{}),
	}
	engine := newRetirementTestEngine(t, ctx, coordinator)
	writer, err := engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	{
		createdObject, err := writer.CreateObject(ctx, "retirement/close-publish", nil)
		world.ReleaseObjectState(createdObject)
		if err != nil {
			writer.Discard()
			t.Fatal(err)
		}
	}

	// Commit the writer and wait for publication.
	commitDone := make(chan error, 1)
	go func() {
		_, err := writer.CommitBlockTransaction(ctx)
		commitDone <- err
	}()
	select {
	case <-coordinator.entered:
	case <-ctx.Done():
		t.Fatalf("commit did not reach coordinator publication: %v", ctx.Err())
	}

	// Require Close to wait for publication cleanup.
	closeDone := make(chan error, 1)
	go func() { closeDone <- engine.Close() }()
	select {
	case err := <-closeDone:
		t.Fatalf("Engine.Close returned before published commit cleanup: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Release publication and require Close to join cleanup.
	close(coordinator.proceed)
	if err := <-commitDone; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatalf("Engine.Close did not join published commit cleanup: %v", ctx.Err())
	}
}

type blockingPublishCoordinator struct {
	coord.Coordinator
	entered chan struct{}
	proceed chan struct{}
}

func (c *blockingPublishCoordinator) WaitAcquireWriteLease(
	ctx context.Context,
	scope coord.Scope,
) (coord.WriteLease, error) {
	lease, err := c.Coordinator.WaitAcquireWriteLease(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &blockingPublishLease{
		WriteLease: lease,
		entered:    c.entered,
		proceed:    c.proceed,
	}, nil
}

type blockingPublishLease struct {
	coord.WriteLease
	entered chan struct{}
	proceed chan struct{}
}

func (l *blockingPublishLease) Publish(
	ctx context.Context,
	event coord.Event,
) (*coord.Snapshot, error) {
	close(l.entered)
	select {
	case <-l.proceed:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return l.WriteLease.Publish(ctx, event)
}

type lockCheckingCoordinator struct {
	coord.Coordinator
	engine                   func() *Engine
	leaseReleased            bool
	leaseReleaseUnderEngine  bool
	writerReleaseUnderEngine bool
}

func (c *lockCheckingCoordinator) WaitAcquireWriteLease(
	ctx context.Context,
	scope coord.Scope,
) (coord.WriteLease, error) {
	lease, err := c.Coordinator.WaitAcquireWriteLease(ctx, scope)
	if err != nil {
		return nil, err
	}
	return &lockCheckingLease{
		WriteLease: lease,
		release: func() {
			// Check whether lease release holds the engine lock.
			c.leaseReleased = true
			c.leaseReleaseUnderEngine = callerHoldsEngineLock(c.engine())
		},
	}, nil
}

// callerHoldsEngineLock reports whether the calling goroutine holds
// Engine.bcast. A TryLock cannot tell the caller from the head watch, whose
// followHead briefly takes the lock, so another goroutine takes the lock: it
// succeeds once any other holder lets go, and only a caller that holds the
// lock while waiting here keeps it out past the deadline.
func callerHoldsEngineLock(engine *Engine) bool {
	// Take and drop the engine lock on another goroutine.
	acquired := make(chan struct{})
	go func() {
		locked := engine.bcast.Lock()
		locked.Unlock()
		close(acquired)
	}()

	// Wait for it, reporting a lock the caller kept the whole time.
	select {
	case <-acquired:
		return false
	case <-time.After(5 * time.Second):
		return true
	}
}

type lockCheckingLease struct {
	coord.WriteLease
	release func()
}

func (l *lockCheckingLease) Release(ctx context.Context) error {
	l.release()
	return l.WriteLease.Release(ctx)
}

// newRetirementTestEngine opens an Engine on an empty World in the newest
// format, as a new World starts.
func newRetirementTestEngine(
	t *testing.T,
	ctx context.Context,
	coordinator coord.Coordinator,
) *Engine {
	t.Helper()
	return newFormatTestEngine(t, ctx, coordinator, NewestWorldFormat)
}

// newFormatTestEngine opens an Engine on an empty World in format, over a
// local authority on coordinator when one is given.
func newFormatTestEngine(
	t *testing.T,
	ctx context.Context,
	coordinator coord.Coordinator,
	format WorldFormat,
) *Engine {
	// Open the engine testbed.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Build the engine root, an empty World in format.
	base, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.Release)
	btx, bcs := base.BuildTransaction(nil)
	root := NewWorld(format, false)
	bcs.SetBlock(root, true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	base.SetRootRef(rootRef)

	// Open the engine, over a local authority on coordinator when one is
	// given, and close it when the test ends.
	var authority world.Authority
	if coordinator != nil {
		const name = "world:retirement"
		if err := base.GetRawBucket().SetRoots(ctx, nil, []block.NamedRoot{{Name: name, Ref: rootRef}}); err != nil {
			t.Fatal(err)
		}
		authority = NewLocalAuthority(le, base, name, coordinator, coord.Scope{VolumeID: "retirement-volume", ObjectStoreID: name})
	}
	engine, err := NewEngine(ctx, le, base, world_mock.LookupMockOp, authority, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Error(err)
		}
	})
	return engine
}

// TestEngineWriterLeaseEndsStalledWrite proves a leased write that stays idle
// past its lease lets the next writer in and never applies, while a leased
// write whose single server-side operation takes longer than the lease, a
// leased write that commits in time, and an unleased write keep their writer.
func TestEngineWriterLeaseEndsStalledWrite(t *testing.T) {
	t.Setenv(world.WriterLeaseEnv, "100ms")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	engine := newRetirementTestEngine(t, ctx, nil)
	leased := world.WithWriterLease(ctx)
	hasObject := func(key string) bool {
		t.Helper()
		reader, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Discard()
		obj, found, err := reader.GetObject(ctx, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	create := func(wtx world.Tx, key string) error {
		obj, err := wtx.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		return err
	}

	// A leased write stalls after writing, holding the writer.
	stalled, err := engine.NewTransaction(leased, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Discard()
	if err := create(stalled, "lease/stalled"); err != nil {
		t.Fatal(err)
	}

	// The next writer opens once the lease ends, and its commit applies.
	nextCtx, nextCancel := context.WithTimeout(ctx, 3*time.Second)
	defer nextCancel()
	next, err := engine.NewTransaction(nextCtx, true)
	if err != nil {
		t.Fatalf("stalled leased write kept the writer: %v", err)
	}
	if err := create(next, "lease/next"); err != nil {
		t.Fatal(err)
	}
	if err := next.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// The stalled write reports the expiry as a supersession, so its writer
	// runs the change again, and nothing it wrote is ever visible.
	if err := create(stalled, "lease/stalled-late"); !errors.Is(err, world.ErrWriterLeaseExpired) {
		t.Fatalf("write after expiry = %v, want %v", err, world.ErrWriterLeaseExpired)
	}
	err = stalled.Commit(ctx)
	if !errors.Is(err, world.ErrWriterLeaseExpired) || !world.IsSuperseded(err) {
		t.Fatalf("commit after expiry = %v, want a superseded %v", err, world.ErrWriterLeaseExpired)
	}
	if hasObject("lease/stalled") || hasObject("lease/stalled-late") {
		t.Fatal("expired write applied")
	}
	if !hasObject("lease/next") {
		t.Fatal("next writer's commit did not apply")
	}

	// A leased write that commits within its lease applies, and its lease
	// later ends nothing.
	quick, err := engine.NewTransaction(leased, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := create(quick, "lease/quick"); err != nil {
		t.Fatal(err)
	}
	if err := quick.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if !hasObject("lease/quick") {
		t.Fatal("leased write that committed in time did not apply")
	}

	// A leased write whose single server-side operation takes longer than the
	// lease keeps its writer while the operation runs and still commits.
	slow, err := engine.NewTransaction(leased, true)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Discard()
	if err := slow.AccessCayleyGraph(ctx, true, func(context.Context, world.CayleyHandle) error {
		time.Sleep(250 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatalf("long server-side operation failed: %v", err)
	}
	if err := create(slow, "lease/slow"); err != nil {
		t.Fatalf("write after long server-side operation failed: %v", err)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatalf("commit after long server-side operation failed: %v", err)
	}
	if !hasObject("lease/slow") {
		t.Fatal("leased write with long server-side operation did not apply")
	}

	// After a long server-side operation returns, the idle lease restarts and
	// still expires a client that stalls before committing.
	afterOp, err := engine.NewTransaction(leased, true)
	if err != nil {
		t.Fatal(err)
	}
	defer afterOp.Discard()
	if err := afterOp.AccessCayleyGraph(ctx, true, func(context.Context, world.CayleyHandle) error {
		time.Sleep(250 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatalf("long server-side operation before stall failed: %v", err)
	}
	if err := create(afterOp, "lease/after-op"); err != nil {
		t.Fatal(err)
	}
	afterCtx, afterCancel := context.WithTimeout(ctx, 3*time.Second)
	defer afterCancel()
	afterNext, err := engine.NewTransaction(afterCtx, true)
	if err != nil {
		t.Fatalf("stalled leased write kept the writer after long operation: %v", err)
	}
	afterNext.Discard()
	if err := afterOp.Commit(ctx); !errors.Is(err, world.ErrWriterLeaseExpired) {
		t.Fatalf("commit after post-op stall = %v, want %v", err, world.ErrWriterLeaseExpired)
	}
	if hasObject("lease/after-op") {
		t.Fatal("expired write after long operation applied")
	}

	// An unleased write keeps the writer past the lease.
	held, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Discard()
	waitCtx, waitCancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer waitCancel()
	if other, err := engine.NewTransaction(waitCtx, true); err == nil {
		other.Discard()
		t.Fatal("unleased write lost the writer to its lease")
	}
	if err := create(held, "lease/held"); err != nil {
		t.Fatal(err)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !hasObject("lease/held") {
		t.Fatal("unleased write did not apply")
	}
}

// TestEngineRetireDuringWriteOperation checks that a write whose engine retires
// while one of its operations runs reports the retirement, which its caller
// runs again on the successor, and not a bare discard.
func TestEngineRetireDuringWriteOperation(t *testing.T) {
	// Retire the engine from inside an operation of an open write.
	ctx := t.Context()
	engine := newRetirementTestEngine(t, ctx, nil)
	write, err := engine.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer write.Discard()
	err = write.performOp(ctx, func(inner *Tx) error {
		if err := engine.Retire(); err != nil {
			return err
		}
		obj, _, err := inner.GetObject(ctx, "absent")
		world.ReleaseObjectState(obj)
		return err
	})
	if !errors.Is(err, world.ErrEngineRetired) {
		t.Fatalf("operation across a retirement = %v, want world.ErrEngineRetired", err)
	}
}
