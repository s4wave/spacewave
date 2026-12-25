package world_block

import (
	"context"
	stderrors "errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
)

// EngineTx is an engine transaction wrapping the Tx object, returned by
// Engine.NewTransaction.
type EngineTx struct {
	// rel is set once the transaction committed or was discarded.
	rel atomic.Bool
	// engine is the engine the transaction belongs to.
	engine *Engine

	// readTx is read without a lock. A read snapshot replaces it under
	// Engine.snapBcast.
	readTx atomic.Pointer[Tx]
	// readRoot is the World root a read snapshot opened at, which a storage
	// refresh reopens and the read-root roster retains.
	readRoot *bucket.ObjectRef
	// readHead holds the head a read snapshot opened at, so its object
	// reads follow refs without the Engine lock. Swapped out under
	// Engine.snapBcast when the snapshot detaches or reopens its storage.
	readHead atomic.Pointer[heldHead]
	// writeTx is the mutable transaction, nil for a read snapshot.
	writeTx *Tx
	// baseHeadRef is the head the write transaction builds on.
	baseHeadRef *bucket.ObjectRef
	// privateBase is the cursor at a base the engine has not published, such
	// as an admitted candidate's root, owned by the transaction until it
	// retires. Nil when the transaction builds on the published head.
	privateBase *bucket_lookup.Cursor
	// operation is the encoded World operation batch a recording
	// transaction proposes as its Candidate's Operation, set before Commit.
	operation []byte
	// recordedRoots are the roots operation references as payloads, set with
	// operation.
	// The commit keeps each beside the blocks its new root reaches, so a root
	// the batch set and then replaced or deleted, or a payload the World does
	// not reach, is still stored with the operation that references it.
	recordedRoots []*block.BlockRef
	// refusal is what Commit returns instead of committing, or nil; see
	// world.FirstTryRefusal.
	refusal error
	// forkDrained reports that the fork the operation was recorded on wrote a
	// payload to its stage early, set with operation. Only that stage holds it.
	forkDrained bool
	// turn is the Authority's write turn, held from the open until the commit
	// is decided or the transaction is discarded. Moved out under the Engine
	// lock.
	turn world.Turn
	// committing is set under the Engine lock once Commit owns the
	// transaction, so Close leaves it, and its stage, to the commit.
	committing bool
	// leaseMtx guards lease, leaseOps, leaseGen and leaseStopped.
	leaseMtx sync.Mutex
	// leaseDur is the idle writer lease duration, or zero for an unleased
	// write. Set once under the Engine lock before the write is returned.
	leaseDur time.Duration
	// lease ends a leased write that stays idle past leaseDur, or is nil
	// while unleased, paused for a server-side operation, or stopped.
	lease *time.Timer
	// leaseOps counts server-side operations currently running on this write.
	leaseOps int
	// leaseGen advances on every pause or stop so a stale timer callback
	// ignores an earlier idle period.
	leaseGen uint64
	// leaseStopped is set once the write commits, expires, or detaches so no
	// operation completion restarts the idle timer.
	leaseStopped bool
	// expired is set once the lease ended the write before Commit or
	// Discard claimed it, so an operation on it reports the expiry.
	expired atomic.Bool
}

// newEngineTx constructs a new EngineTx.
func newEngineTx(e *Engine, writeTx *Tx) *EngineTx {
	return &EngineTx{writeTx: writeTx, engine: e}
}

// Fork forks the current world state into a completely separate world state.
//
// Creates a new block transaction.
func (e *EngineTx) Fork(ctx context.Context) (world.WorldState, error) {
	return performOpValue(ctx, e, func(tx *Tx) (world.WorldState, error) {
		return tx.Fork(ctx)
	})
}

// Commit commits the transaction to storage.
// Can return an error to indicate tx failure.
// If not write, returns ErrNotWrite.
func (e *EngineTx) Commit(ctx context.Context) error {
	_, err := e.CommitBlockTransaction(ctx)
	return err
}

// CommitBlockTransaction implements Commit but additionally returns the updated ObjectRef.
// Commit commits the transaction to storage.
// Can return an error to indicate tx failure.
// If not write, returns ErrNotWrite.
//
// The commit runs the World's commit state machine over the Authority. Open
// is the transaction itself. Sealing its blocks and proposing them as a
// Candidate moves it to Admitted, which ends the turn and the writer slot, so
// the next writer begins on the candidate while this one waits. The
// Authority's decision moves it to Superseded, which returns
// world.ErrSuperseded so the writer rebases, or on to Durable, when the
// engine publishes the head the Admission reports, which a Space's Authority
// may have rebased onto operations the writer did not build on. The local
// Authority decides and makes the head durable within Admit, in one Volume
// transaction.
func (e *EngineTx) CommitBlockTransaction(ctx context.Context) (*bucket.ObjectRef, error) {
	// Start the commit trace.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/engine-tx/commit-block-transaction")
	defer task.End()

	// Require a writable transaction.
	if e.writeTx == nil {
		e.Discard()
		return nil, tx.ErrNotWrite
	}
	if e.refusal != nil {
		e.Discard()
		return nil, e.refusal
	}

	// Set rel and stop the idle lease before moving the turn out of Engine
	// state. A commit that finds rel already set returns the ended error.
	if e.rel.Swap(true) {
		return nil, e.endedErr()
	}
	e.stopLease()

	// Move the turn into commit-local state.
	locked := e.engine.bcast.Lock()
	if e.engine.writeTx != e {
		locked.Unlock()
		return nil, e.endedErr()
	}
	turn := e.turn
	e.turn = nil
	e.committing = true
	e.engine.committing++
	defer e.engine.finishCommit()
	locked.Unlock()

	// Seal the transaction's blocks under its new root and propose them.
	nextRootRef, adm, rootBlock, changes, err := e.admit(ctx, turn)
	if e.engine.authority == nil {
		return e.publishCallerHead(ctx, turn, nextRootRef, rootBlock, changes, err)
	}

	// Record the candidate the next writer may build on.
	locked = e.engine.bcast.Lock()
	if err == nil && adm != nil {
		e.engine.admitted = &admittedHead{root: nextRootRef.GetRootRef(), world: rootBlock}
	}

	// End the turn and the writer slot now that the Authority holds the
	// candidate.
	var writer engineRetirement
	if e.engine.writeTx == e {
		writer = e.detachLocked()
	}
	writer.turn = turn
	retirement := e.engine.beginRetirementLocked(writer)
	locked.Unlock()
	e.engine.drainRetirement(ctx, retirement)
	if errors.Is(err, errUnchangedOnProvisionalBase) {
		return e.settleUnchanged(ctx, turn, nextRootRef)
	}
	if err != nil || adm == nil {
		return nextRootRef, err
	}

	// Wait outside the turn. On deadline, leave the queued operation with
	// the Authority: Release could remove it before the driver takes it.
	published, seqno, err := e.waitDurable(ctx, adm, nextRootRef)
	if !errors.Is(err, errDurabilityDeadline) {
		defer adm.Release()
	}
	if err != nil {
		return nil, namedUnknown(adm, err)
	}
	if !published.EqualsRef(nextRootRef) {
		rootBlock = nil
		changes = nil
	}

	// Publish the receipt's head unless one at or past its seqno is
	// published, as a head the watch reported or the next writer's durable
	// base, which holds this candidate's change or a later one. The
	// Authority keeps the head's blocks until the deferred Release. A
	// rebased head's root is decoded before taking the Engine lock, so the
	// install reads no block under it. A durable commit stays a success when
	// the engine closed meanwhile, or the decode or install failed: the
	// Authority holds its head, and the head watch or the next open installs
	// it.
	if !e.engine.publishedBelow(seqno) {
		return published, nil
	}
	if rootBlock == nil {
		if rootBlock, err = e.engine.decodeRoot(e.engine.closing, published, e.engine.writeBlockStore); err != nil {
			if e.engine.closing.Err() == nil && !errors.Is(err, ErrEngineClosed) {
				e.engine.le.WithError(err).Warn("unable to read a durable World head; the authority holds it")
			}
			return published, nil
		}
	}
	locked = e.engine.bcast.Lock()
	retirement = engineRetirement{}
	if !e.engine.closed && e.engine.publishedBelow(seqno) {
		if !e.engine.head.root.GetRef().EqualsRef(e.baseHeadRef) {
			changes = nil
		}
		var installErr error
		retirement, installErr = e.engine.installRootRefLocked(ctx, published, false, rootBlock, changes)
		if installErr != nil {
			e.engine.le.WithError(installErr).Warn("unable to publish a durable World head; the authority holds it")
		} else if p := e.engine.pub.Load(); p != nil {
			e.engine.direct = &world.Head{Root: published.GetRootRef().Clone(), Seqno: p.seqno, Durable: true}
		}
	}
	locked.Unlock()
	e.engine.drainRetirement(ctx, retirement)
	return published, nil
}

// publishCallerHead finishes the commit of an engine without an Authority,
// whose caller owns the head and may replace it while the commit runs: the
// writer keeps its slot until its head is published, and a commit whose
// writer the caller detached is discarded.
func (e *EngineTx) publishCallerHead(
	ctx context.Context,
	turn world.Turn,
	next *bucket.ObjectRef,
	rootBlock *World,
	changes *changeSummary,
	err error,
) (*bucket.ObjectRef, error) {
	// Publish the head unless the caller replaced it.
	var retirement engineRetirement
	locked := e.engine.bcast.Lock()
	detached := e.engine.writeTx != e
	if err == nil && detached {
		err = e.endedErr()
	}
	if err == nil && !e.engine.closed && !next.EqualsRef(e.baseHeadRef) {
		if !e.engine.head.root.GetRef().EqualsRef(e.baseHeadRef) {
			changes = nil
		}
		retirement, err = e.engine.installRootRefLocked(ctx, next, false, rootBlock, changes)
	}

	// Detach this writer even when the commit failed, and end its turn
	// before its writer slot in the same retirement.
	var writer engineRetirement
	if e.engine.writeTx == e {
		writer = e.detachLocked()
	}
	writer.turn = turn
	if retirement.empty() {
		retirement = e.engine.beginRetirementLocked(writer)
	} else {
		retirement.readTx, retirement.readHead, retirement.writeTx = writer.readTx, writer.readHead, writer.writeTx
		retirement.turn, retirement.base, retirement.writeTxRel = writer.turn, writer.base, writer.writeTxRel
	}
	locked.Unlock()
	e.engine.drainRetirement(ctx, retirement)
	if err != nil {
		return nil, err
	}
	return next, nil
}

// ProvisionalNoopGuardEnv set to "off" restores success for unchanged writes
// built on provisional heads without waiting for the base's decision. With the
// guard on, such a write succeeds once its base is accepted and returns
// world.ErrSuperseded when the base is refused.
const ProvisionalNoopGuardEnv = "SPACEWAVE_WORLD_PROVISIONAL_NOOP_GUARD"

// errUnchangedOnProvisionalBase marks, between admit and the commit's end, a
// write that changed nothing on a base the Authority had not decided.
var errUnchangedOnProvisionalBase = errors.New("unchanged write on provisional World head")

// admit seals the transaction's blocks under its new root and proposes them
// to the Authority as the head after the base. It returns the root, the
// Admission, the decoded World root for the head's readers, the transaction's
// detached summary. A transaction that changed nothing needs no Admission.
func (e *EngineTx) admit(ctx context.Context, turn world.Turn) (*bucket.ObjectRef, world.Admission, *World, *changeSummary, error) {
	// Capture changes and seal the transaction's blocks under its new root.
	nroot, changes, err := e.writeTx.commitChanges(ctx)
	if isCoordinatedWriteSnapshotError(err) {
		err = errors.Wrap(world.ErrSuperseded, "commit world blocks")
	}
	if err == nil {
		err = nroot.Validate(false)
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}

	// An unchanged root holds only if its base holds. A provisional base can
	// still be refused, so the commit settles it after leaving the writer.
	base := e.baseHeadRef.GetRootRef()
	if nroot.EqualsRef(base) {
		if e.engine.authority != nil {
			// A zero turn base is an empty World, not a pending candidate.
			turnBase := turn.Base()
			if !turnBase.Durable && !turnBase.Root.GetEmpty() && os.Getenv(ProvisionalNoopGuardEnv) != "off" {
				return e.baseHeadRef.Clone(), nil, nil, nil, errUnchangedOnProvisionalBase
			}
		}
		return e.baseHeadRef.Clone(), nil, nil, nil, nil
	}
	next := e.baseHeadRef.Clone()
	next.RootRef = nroot

	// Borrow the blocks the new root and the recorded payload roots reach
	// from the write buffer, children before parents, and read the seqno and
	// root the head's readers need.
	batch, seqno, rootBlock, err := e.writeTx.takeCandidate(ctx, nroot, e.recordedRoots)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	// Register the ChangeSet before Admit so followHead sees it if the
	// Authority publishes the candidate before Admit returns.
	var confirmDurable func(world.Head)
	if e.engine.authority != nil {
		pending := e.engine.registerPendingChange(base, nroot, changes)
		confirmDurable = pending.confirm
	}

	// Propose the candidate. Admit takes the entries: once it returns, the
	// buffer's copy is no longer needed.
	adm, err := turn.Admit(ctx, world.Candidate{
		Base:           base.Clone(),
		Root:           nroot.Clone(),
		Seqno:          seqno,
		Entries:        batch.Entries,
		Staged:         batch.Drained || e.forkDrained,
		Operation:      e.operation,
		ConfirmDurable: confirmDurable,
	})
	batch.Complete(err)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return next, adm, rootBlock, changes, nil
}

// DurabilityTimeoutEnv names the server-side budget for waiting on an
// admitted World write. It accepts a positive Go duration or "off" for the
// unbounded wait. An unset or invalid setting uses 30 seconds.
const DurabilityTimeoutEnv = "SPACEWAVE_WORLD_DURABILITY_TIMEOUT"

// defaultDurabilityTimeout bounds the wait when no valid override is set.
const defaultDurabilityTimeout = 30 * time.Second

// errDurabilityDeadline marks a wait that spent the server budget, not a
// decision by the Authority.
var errDurabilityDeadline = errors.Wrap(world.ErrDurabilityUnknown, "durability wait deadline exceeded")

// durabilityTimeout reads the current budget for a newly admitted write.
func durabilityTimeout() time.Duration {
	// Keep the previous unbounded wait available at runtime.
	value := os.Getenv(DurabilityTimeoutEnv)
	if value == "off" {
		return 0
	}

	// An invalid duration must not disable the bound.
	if budget, err := time.ParseDuration(value); err == nil && budget > 0 {
		return budget
	}
	return defaultDurabilityTimeout
}

// WithDurabilityTimeout bounds a wait for an already admitted World write.
// Expiry reports an unknown outcome, never a refusal or permission to replay.
func WithDurabilityTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if budget := durabilityTimeout(); budget > 0 {
		return context.WithTimeoutCause(ctx, budget, errDurabilityDeadline)
	}
	return context.WithCancel(ctx)
}

// settleUnchanged finishes a write that changed nothing on a base the
// Authority had not decided. Such a write is a read of that base, so it holds
// exactly when the base does: it returns the base once the Authority accepts
// it, and world.ErrSuperseded, for a rerun on the new head, when the base is
// refused. Replaying it before the decision would only meet another undecided
// head while writers keep the World busy. The wait runs after the writer and
// turn ended, so other writers proceed, and it shares a changed write's
// durability budget. Nothing was written, so the end of ctx or of the budget
// also permits a rerun.
func (e *EngineTx) settleUnchanged(ctx context.Context, turn world.Turn, base *bucket.ObjectRef) (*bucket.ObjectRef, error) {
	// Bound the wait by the caller, engine close and the durability budget.
	waitCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(e.engine.closing, func() { cancel(ErrEngineClosed) })
	defer stop()
	waitCtx, stopWait := WithDurabilityTimeout(waitCtx)
	defer stopWait()

	// Succeed on an accepted base and rerun after any other outcome.
	decision, err := turn.WaitBase(waitCtx)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil {
		return nil, errors.Wrapf(world.ErrSuperseded, "unchanged write on an undecided World base: %v", err)
	}
	if decision != world.Accepted {
		return nil, errors.Wrapf(world.ErrSuperseded, "unchanged write on a World base that was %s", decision)
	}
	return base, nil
}

// waitDurable waits for the Authority's decision and record, and returns the
// head to publish with its seqno. The writer turn has ended but the Authority still owns the
// admitted operation and its payloads. The request's cancellation cannot end
// the wait. Expiry leaves queued work with the Authority and never permits
// replay: neither elapsed time nor head progress proves that this candidate
// applied or was refused.
func (e *EngineTx) waitDurable(ctx context.Context, adm world.Admission, next *bucket.ObjectRef) (*bucket.ObjectRef, uint64, error) {
	// Keep the request values, but bound the wait by engine close or the
	// server's budget, with one budget for both waits and reconciliation.
	req := ctx
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	stop := context.AfterFunc(e.engine.closing, func() { cancel(world.ErrDurabilityUnknown) })
	defer stop()
	ctx, stopWait := WithDurabilityTimeout(ctx)
	defer stopWait()

	// A decision returned by the Authority can settle the write even if
	// the wait was canceled at the same time.
	decision, err := adm.WaitDecided(ctx)
	switch {
	case decision == world.Superseded:
		head := adm.Head()
		e.awaitDecidingHead(req, ctx, head)
		return nil, 0, errors.Wrapf(world.ErrSuperseded, "head moved to seqno %d", head.Seqno)
	case decision == world.Undecided && ctx.Err() != nil:
		return nil, 0, context.Cause(ctx)
	case decision != world.Accepted && err == nil:
		return nil, 0, errors.Errorf("world candidate %s", decision)
	case err != nil:
		return nil, 0, err
	}

	// Wait for the record that makes the head durable, and publish the head
	// the Admission reports, which holds the candidate's change.
	if _, err = adm.WaitDurable(ctx); err == nil {
		if head := adm.Head(); !head.Root.GetEmpty() && !head.Root.EqualsRef(next.GetRootRef()) {
			published := next.Clone()
			published.RootRef = head.Root.Clone()
			return published, head.Seqno, nil
		}
		return next, adm.Seqno(), nil
	}

	// Reconcile a lost report only while the wait is live. An Authority's
	// Head may return a result even when its context ended during the read.
	if cause := context.Cause(ctx); cause != nil {
		return nil, 0, cause
	}
	head, herr := e.engine.authority.Head(ctx)
	switch {
	case ctx.Err() != nil:
		return nil, 0, context.Cause(ctx)
	case herr != nil:
		// The Authority accepted the candidate, so a failed reconcile leaves
		// its outcome unknown. The head read's error stays text: its
		// sentinels, such as a stale generation, would read as a refusal and
		// replay a write that may be durable.
		if !errors.Is(err, world.ErrDurabilityUnknown) {
			err = stderrors.Join(world.ErrDurabilityUnknown, err)
		}
		return nil, 0, errors.Wrapf(err, "read head: %v", herr)
	// For a live wait, the accepted candidate is on the Authority's linear
	// order: its root or a later head confirms an ordinary lost report.
	case head.Root.EqualsRef(next.GetRootRef()):
		return next, adm.Seqno(), nil
	case head.Seqno > adm.Seqno():
		published := next.Clone()
		published.RootRef = head.Root.Clone()
		return published, head.Seqno, nil
	case errors.Is(err, world.ErrDurabilityUnknown):
		return nil, 0, err
	}
	return nil, 0, stderrors.Join(errors.Wrapf(world.ErrSuperseded, "candidate lost: head at seqno %d", head.Seqno), err)
}

// awaitDecidingHead waits until the engine publishes a head at or past head,
// the head an Authority named when it superseded this writer's candidate.
//
// Invariant: a commit that returns world.ErrSuperseded returns after the
// engine's readers reach the head that refused it, so the writer's next read
// rebuilds on that head instead of the base it lost on. An Authority decides
// without waiting for its head watch, so without this wait the rerun could
// read the old base and lose the root check again.
//
// The head watch installs the head (followHead); a commit never publishes a
// head it was refused on, since the Authority keeps no blocks for it. The
// wait only orders the writer's next read and cannot change the decision, so
// it ends quietly with the request, engine close, or the durability budget
// (bounded) and leaves the rerun to read whatever head is published then.
func (e *EngineTx) awaitDecidingHead(req, bounded context.Context, head world.Head) {
	ctx, cancel := context.WithCancel(bounded)
	defer cancel()
	defer context.AfterFunc(req, cancel)()
	_, _ = e.engine.WaitSeqno(ctx, head.Seqno)
}

// namedUnknown names adm's signed operation in err when err leaves the
// outcome unknown without naming it, as the deadline and engine close do, so
// the writer can wait for the operation to settle (world.SettleWaiter). err
// stays the cause. Before the Authority signed the operation it has no hash,
// and err is returned as is.
func namedUnknown(adm world.Admission, err error) error {
	var named *world.DurabilityUnknownError
	if !errors.Is(err, world.ErrDurabilityUnknown) || stderrors.As(err, &named) {
		return err
	}
	if opHash := adm.OpHash(); len(opHash) != 0 {
		return &world.DurabilityUnknownError{OpHash: opHash, Err: err}
	}
	return err
}

// Discard cancels the transaction.
// If called after Commit, does nothing.
// Cannot return an error.
// Can be called unlimited times.
func (e *EngineTx) Discard() {
	// Stop when another lifecycle path already released this transaction.
	if e.rel.Swap(true) {
		return
	}

	// A read snapshot detaches without the Engine lock, so releasing it never
	// waits on a writer holding bcast.
	if e.writeTx == nil {
		e.engine.discardSnapshot(e)
		return
	}

	e.retireWrite()
}

// startLease records lease and arms the idle timer for a newly registered
// leased write.
func (e *EngineTx) startLease(lease time.Duration) {
	e.leaseMtx.Lock()
	defer e.leaseMtx.Unlock()
	e.leaseDur = lease
	e.armLeaseLocked()
}

// armLeaseLocked starts the idle timer for the current generation. The caller
// must hold leaseMtx with leaseOps == 0 and !leaseStopped.
func (e *EngineTx) armLeaseLocked() {
	gen := e.leaseGen
	e.lease = time.AfterFunc(e.leaseDur, func() { e.expire(gen) })
}

// pauseLease stops the idle timer while a server-side operation runs on a
// leased write and returns a callback that restarts it once no operations
// remain in flight. It returns world.ErrWriterLeaseExpired if the lease
// already ended the write.
func (e *EngineTx) pauseLease() (func(), error) {
	// An unleased write has no idle timer to pause.
	if e.leaseDur <= 0 {
		return func() {}, nil
	}

	// Stop the active idle timer and count the in-flight operation.
	e.leaseMtx.Lock()
	if e.leaseStopped {
		e.leaseMtx.Unlock()
		if e.expired.Load() {
			return nil, world.ErrWriterLeaseExpired
		}
		return func() {}, nil
	}
	e.leaseOps++
	e.leaseGen++
	if e.lease != nil {
		e.lease.Stop()
		e.lease = nil
	}
	e.leaseMtx.Unlock()
	return e.resumeLease, nil
}

// resumeLease records the end of a server-side operation and restarts the idle
// timer once no operations remain in flight on a live write.
func (e *EngineTx) resumeLease() {
	e.leaseMtx.Lock()
	defer e.leaseMtx.Unlock()
	e.leaseOps--
	if e.leaseOps == 0 && !e.leaseStopped && !e.rel.Load() {
		e.armLeaseLocked()
	}
}

// stopLease permanently stops the idle timer so a detached, expired, or
// committing write cannot expire later.
func (e *EngineTx) stopLease() {
	// An unleased write has no idle timer to stop.
	if e.leaseDur <= 0 {
		return
	}

	// Mark the lease stopped and disarm any active idle timer.
	e.leaseMtx.Lock()
	defer e.leaseMtx.Unlock()
	e.leaseStopped = true
	e.leaseGen++
	if e.lease != nil {
		e.lease.Stop()
		e.lease = nil
	}
}

// expire ends a leased write that stayed idle past its lease, so a remote
// holder that stalls between operations cannot keep every other writer
// waiting, nor a fork keep its head and its blocks. It ignores stale timer
// callbacks superseded by a running operation, Commit, or Discard, and marks
// the write expired before claiming it so a Commit that loses the race reports
// the expiry.
func (e *EngineTx) expire(gen uint64) {
	// Ignore callbacks from an older idle period or a write that is busy or
	// already claimed.
	e.leaseMtx.Lock()
	if e.leaseStopped || e.leaseOps > 0 || e.leaseGen != gen || e.rel.Load() {
		e.leaseMtx.Unlock()
		return
	}

	// Stop the lease and claim the transaction, clearing the expiry mark if
	// Commit or Discard claimed it in between.
	e.leaseStopped = true
	e.lease = nil
	e.expired.Store(true)
	claimed := !e.rel.Swap(true)
	if !claimed {
		e.expired.Store(false)
	}
	e.leaseMtx.Unlock()
	if !claimed {
		return
	}

	// Discard the write so the next writer acquires.
	e.engine.le.WithField("lease", e.leaseDur).Warn("World write went quiet past its lease; discarding it")
	e.retireWrite()
}

// retireWrite detaches a claimed write transaction under the Engine lock,
// then drains it after unlocking.
func (e *EngineTx) retireWrite() {
	locked := e.engine.bcast.Lock()
	retirement := e.engine.beginRetirementLocked(e.detachLocked())
	locked.Unlock()
	e.engine.drainRetirement(context.Background(), retirement)
}

// endedErr returns the error an operation on a transaction the engine or its
// owner ended reports: errEngineRetired once the engine retired,
// world.ErrWriterLeaseExpired once its lease ended it, and tx.ErrDiscarded
// otherwise.
func (e *EngineTx) endedErr() error {
	if e.engine.retired.Load() {
		return errEngineRetired
	}
	if e.expired.Load() {
		return world.ErrWriterLeaseExpired
	}
	return tx.ErrDiscarded
}

// detachSnapshotLocked removes this read snapshot from Engine.snapshotTxs
// and returns its state and held head for release. It returns nothing when
// another path already detached it. The caller must hold Engine.snapBcast.
func (e *EngineTx) detachSnapshotLocked() engineRetirement {
	// Mark the snapshot discarded, then detach it exactly once.
	e.rel.Store(true)
	if _, ok := e.engine.snapshotTxs[e]; !ok {
		return engineRetirement{}
	}
	delete(e.engine.snapshotTxs, e)
	return engineRetirement{readTx: e.readTx.Load(), readHead: e.readHead.Swap(nil)}
}

// detachLocked removes this write transaction from Engine.writeTx or
// Engine.forks without waiting for its transaction locks or Authority turn.
func (e *EngineTx) detachLocked() engineRetirement {
	// Mark the transaction discarded and stop its lease before removing its
	// Engine registrations.
	e.rel.Store(true)
	e.stopLease()
	retirement := engineRetirement{
		readTx:   e.readTx.Load(),
		readHead: e.readHead.Swap(nil),
		writeTx:  e.writeTx,
		turn:     e.turn,
		base:     e.privateBase,
	}
	e.turn = nil
	e.privateBase = nil

	// Drop a fork's registration, or move Engine.writeTxRel into the
	// retirement, which releases the serialized write turn after the Engine
	// lock drops.
	delete(e.engine.forks, e)
	if e.engine.writeTx == e {
		e.engine.writeTx = nil
		retirement.writeTxRel = e.engine.writeTxRel
		e.engine.writeTxRel = nil
	}
	return retirement
}

// GetReadOnly returns if the state is read-only.
func (e *EngineTx) GetReadOnly() bool {
	return e.writeTx == nil
}

// Sync fences durable storage through the engine.
func (e *EngineTx) Sync(ctx context.Context) (bool, error) {
	return e.engine.Sync(ctx)
}

// _ is a type assertion
var (
	_ world.Tx                 = (*EngineTx)(nil)
	_ world.WorldState         = (*EngineTx)(nil)
	_ world.ForkableWorldState = (*EngineTx)(nil)
)
