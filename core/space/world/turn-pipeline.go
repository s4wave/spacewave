package space_world

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
)

// turnPipeline owns local write proposal serialization, pending admissions,
// and unknown-outcome settle fencing for an Adapter.
//
// Invariants:
//   - turnMtx serializes proposals from Begin to Release.
//   - Lock order is turnMtx -> bcast and turnMtx -> rootMtx; neither rootLedger
//     nor headTable ever acquires turnMtx.
type turnPipeline struct {
	// turnMtx serializes proposals from Begin to Release.
	turnMtx csync.Mutex
	// queue queues admitted operations, in admission order.
	queue *opQueue
	// pending holds undecided admissions in admission order.
	pending []*spaceAdmission
	// writer is the last pending candidate head, or head.
	writer world.Head
	// reloading fences later writes until retirement after an unknown outcome.
	reloading bool
	// settles tracks this device's unknown writes across adapters.
	settles *settleSet
	// settleSeq bounds which earlier writes the opening order can settle.
	// It is fixed before opened closes.
	settleSeq uint64
}

// initOp returns the operation that initializes the World when this device
// owns the Space, or nil.
func (a *Adapter) initOp(ctx context.Context) (*WorldOp, error) {
	// Only an owner that is not handing over initializes.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	own, err := snap.GetOwnership(ctx)
	if err != nil {
		return nil, err
	}
	if !own.Owns(a.so.GetPeerID().String()) {
		return nil, nil
	}

	// Build it.
	initOp, err := NewInitWorldOp(a.opts.InitWorldOp)
	if err != nil {
		return nil, err
	}
	return &WorldOp{Body: &WorldOp_InitWorld{InitWorld: initOp}}, nil
}

// Begin takes the local writer turn at the provisional writer head. It refuses
// nonwriters and departing owners, waits for opening replay, and returns
// *sobject.WriteWait while replay waits.
func (a *Adapter) Begin(ctx context.Context) (world.Turn, error) {
	// Refuse a write this participant cannot make.
	if err := a.admitWriter(ctx); err != nil {
		return nil, err
	}

	// Take the turn at the writer head.
	release, err := a.turnMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// End the turn once, which lets go of its base.
	t := &spaceTurn{a: a}
	t.release = sync.OnceFunc(func() {
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.turnBase = world.Head{}
		})
		release()
	})

	// Hold the base live until the turn ends: the engine decodes it outside
	// its lock before its writer registers, while decide or installHead may
	// move a.writer off it.
	var serving bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Read the base and whether the engine serves the World it belongs to.
		t.base = a.writer
		t.gen, t.transforms = a.worldGen, a.headState.GetHeadRef()
		a.turnBase = t.base
		serving = a.worldGen == a.engineGen
		t.base.Durable = t.base.Root.EqualsRef(a.head.Root) && t.base.Seqno == a.head.Seqno
		t.after, t.afterHead = a.writerAdmissionLocked(), a.headState.lastWrite(a.so.GetPeerID().String())
	})

	// The engine cannot build on a World that replaced its own.
	if !serving {
		t.release()
		return nil, world.ErrEngineRetired
	}
	return t, nil
}

// admitWriter waits until the Space takes writes and refuses a participant
// that cannot write, before a turn or a forked write opens.
func (a *Adapter) admitWriter(ctx context.Context) error {
	// Gate before reading the role so reload yields the retryable retirement
	// error, rather than an ended mount's state-read error.
	if err := a.gateWrite(ctx, nil); err != nil {
		return err
	}
	if err := a.checkWrites(ctx); err != nil {
		return err
	}

	// Write nothing under a block key an earlier key epoch's reader holds.
	if err := a.awaitBlockKey(ctx); err != nil {
		return err
	}
	return a.waitServingWorld(ctx)
}

// checkWrites refuses nonwriters and departing owners with tx.ErrNotWrite.
func (a *Adapter) checkWrites(ctx context.Context) error {
	// The role must let the participant write.
	snap, err := a.so.GetSharedObjectState(ctx)
	if err != nil {
		return err
	}
	participant, err := snap.GetParticipantConfig(ctx)
	if err != nil {
		return err
	}
	if !sobject.CanWriteOps(participant.GetRole()) {
		return tx.ErrNotWrite
	}

	// A departing owner writes nothing more.
	own, err := a.ownershipOf(ctx, snap)
	if err != nil {
		return err
	}
	if own.Departing(a.so.GetPeerID().String()) {
		return tx.ErrNotWrite
	}
	return a.noteKeyEpoch(ctx, snap)
}

// newAdmission creates an operation admission with an optional local candidate.
func (a *Adapter) newAdmission(candidate world.Candidate, op []byte, payloads []*block.BlockRef, handlers *PayloadHandlers) *spaceAdmission {
	return &spaceAdmission{a: a, candidate: candidate, op: op, payloads: payloads, handlers: handlers, done: make(chan struct{})}
}

// enqueue queues op after admitted writes; nil is an acknowledgment.
// It bypasses gateWrite because its callers do not choose edits from the head:
// initialization, acknowledgments, fences and root changes replay independently
// of the writer's base. Gating them could stall initialization or reclaim.
func (a *Adapter) enqueue(op []byte) *spaceAdmission {
	adm := a.newAdmission(world.Candidate{}, op, nil, nil)
	a.admit(adm)
	a.queue.push(adm)
	return adm
}

// enqueueOp encodes op and enqueues it.
func (a *Adapter) enqueueOp(op *WorldOp) (*spaceAdmission, error) {
	data, err := op.MarshalVT()
	if err != nil {
		return nil, err
	}
	return a.enqueue(data), nil
}

// admit records adm as pending and makes its candidate the writer head.
func (a *Adapter) admit(adm *spaceAdmission) {
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		adm.transforms = a.headState.GetHeadRef()
		a.admitLocked(adm)
	})
}

// admitWrite checks replay readiness and admits adm under the same bcast hold,
// so replay cannot start waiting between the check and admission.
func (a *Adapter) admitWrite(ctx context.Context, adm *spaceAdmission, turn *spaceTurn) error {
	return a.gateWrite(ctx, func() error {
		// Replay may have replaced both World and engine while the writer built
		// its candidate. An equal root hash does not imply equal transforms.
		if a.blockKeyDueLocked() || (turn != nil && a.worldGen != turn.gen) {
			return errors.Wrap(world.ErrSuperseded, "the Space replaced its block key or World")
		}

		// Only a turn supplies pages for replay to adopt.
		if turn != nil {
			adm.transforms = turn.transforms
		}
		a.admitLocked(adm)
		return nil
	})
}

// admitLocked records adm as pending and makes its candidate the writer head.
// The caller holds bcast.
func (a *Adapter) admitLocked(adm *spaceAdmission) {
	a.pending = append(a.pending, adm)
	if !adm.candidate.Root.GetEmpty() {
		a.writer = world.Head{Root: adm.candidate.Root, Seqno: adm.candidate.Seqno}
	}
}

// checkpointStoreHook lets a test park checkpoint page storage before it
// takes the root lock. A production adapter never sets the hook.
var checkpointStoreHook atomic.Pointer[func(context.Context)]

// admittedHook, when set, sees each candidate keepAdmitted keeps, so a test can
// check what its writer reported.
var admittedHook atomic.Pointer[func(world.Candidate)]

// heldHook, when set, runs after each hold keepAdmitted takes, with whether the
// hold was ordered, and fails the admission with its error, so a test can
// abandon a write between its hold and its queued state write.
var heldHook atomic.Pointer[func(ordered bool) error]

// forceOrderedHolds, set only by tests, orders the holds of an Adapter opened
// on a SharedObject that does not report ordering its block store's writes.
var forceOrderedHolds atomic.Bool

// match finds the pending admission of this exact signed operation. Neither
// identical WorldOp bytes nor a reused local ID proves replay attribution.
func (a *Adapter) match(op *sobject.OrderedOperation) *spaceAdmission {
	// Only this device's operations can match its pending admissions.
	if op.Inner.GetPeerId() != a.so.GetPeerID().String() {
		return nil
	}

	// Match the admission by its published signed receipt hash.
	var out *spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, adm := range a.pending {
			if adm.receipt.MatchesHash(op.Hash) {
				adm.hash = slices.Clone(op.Hash)
				out = adm
				return
			}
		}
	})
	if out != nil {
		return out
	}

	// Settle a write another adapter sent or left unknown.
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		out = a.adoptReplayedLocked(op)
	})
	return out
}

// getCandidate returns the admission's candidate, or nil for none.
func (s *spaceAdmission) getCandidate() *world.Candidate {
	if s == nil || s.candidate.Root.GetEmpty() {
		return nil
	}
	return &s.candidate
}

// place defers applied admissions until head publication. Refusals supersede a
// candidate replayed on a changed base and reject other operations.
func (a *Adapter) place(adm *spaceAdmission, pos spacePosition, ranAgain bool) {
	// Keep an applied operation for the install.
	if pos.reason == "" {
		own := refEqual(pos.state.GetHeadRef().GetRootRef(), adm.candidate.Root)
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if adm.state == admissionQueued {
				adm.state, adm.ownRoot = admissionPlaced, own
			}
		})
		return
	}

	// Decide a refused one.
	decision := world.Rejected
	var err error
	if ranAgain && pos.op.Refused == "" && adm.getCandidate() != nil {
		decision = world.Superseded
	} else {
		err = errors.Wrap(sobject.ErrRejectedOp, pos.reason)
	}
	a.decide([]*spaceAdmission{adm}, decision, pos.reason, err)
}

// installCoverLocked reconciles placed admissions, proves checkpoint coverage
// from held, and returns refused or unknown admissions for decisions outside
// bcast. The caller holds bcast.
func (a *Adapter) installCoverLocked(
	checkpoint *sobject.SOCheckpointInner,
	inCheckpoint, kept []spacePosition,
	peerID string,
	held func(h []byte) *sobject.SOOperationInner,
) (refused, unknown []*spaceAdmission) {
	a.reconcilePlacedLocked(inCheckpoint, kept)
	a.cover = nextCover(a.cover, checkpoint, peerID, held)
	for _, adm := range a.pending {
		switch a.coverLocked(adm) {
		case coverRefused:
			refused = append(refused, adm)
		case coverUnknown:
			unknown = append(unknown, adm)
		case coverNone:
			// The checkpoint does not cover the operation, so it stays pending.
		case coverApplied:
			// coverLocked already marked it covered; the caller installs it.
		}
	}
	return refused, unknown
}

// coverLocked applies checkpoint coverage to a queued admission with a known
// position. Applied admissions wait for installHead. The caller holds bcast.
func (a *Adapter) coverLocked(adm *spaceAdmission) coverOutcome {
	if adm.state != admissionQueued {
		return coverNone
	}
	outcome := a.cover.outcome(adm.pos)
	if outcome == coverApplied {
		adm.state = admissionCovered
	}
	return outcome
}

// reconcilePlacedLocked preserves evidence for placed admissions: covered
// positions become covered, retained positions stay placed, and others requeue.
// Only replay positions, missing operations or checkpoint proof can justify
// acceptance by installHead. The caller holds bcast.
func (a *Adapter) reconcilePlacedLocked(inCheckpoint, kept []spacePosition) {
	holds := func(positions []spacePosition, hash []byte) bool {
		return slices.ContainsFunc(positions, func(pos spacePosition) bool {
			return pos.reason == "" && bytes.Equal(pos.op.Hash, hash)
		})
	}
	for _, adm := range a.pending {
		if adm.state != admissionPlaced {
			continue
		}
		switch {
		case holds(inCheckpoint, adm.hash):
			adm.state = admissionCovered
		case holds(kept, adm.hash):
		default:
			adm.state = admissionQueued
		}
	}
}

// decideCovered rejects proven refusals and reports unknown coverage with
// ErrDurabilityUnknown and ErrOutcomeHidden; a successor cannot settle it.
func (a *Adapter) decideCovered(refused, unknown []*spaceAdmission) {
	const reason = "refused before the installed checkpoint"
	if len(refused) != 0 {
		a.decide(refused, world.Rejected, reason, errors.Wrap(sobject.ErrRejectedOp, reason))
	}
	for _, adm := range unknown {
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), world.ErrOutcomeHidden))
	}
}

// queued handles queue failures and acknowledgments, and decides an operation
// a proven installed checkpoint already covers.
func (a *Adapter) queued(adm *spaceAdmission, pos *sobject.SOOperationPosition, err error) {
	// Keep unknown writes available for settlement rather than resending them.
	switch {
	case errors.Is(err, errBaseUnsigned):
		a.decide([]*spaceAdmission{adm}, world.Superseded, reasonExpectedWrite, nil)
		return
	case errors.Is(err, sobject.ErrStateWriteUnknown):
		if !sobject.ReloadFenceOff {
			a.stopWrites()
		}
		a.fail(adm, durabilityUnknown(adm.receipt.OpHash(), err))
		return
	case errors.Is(err, world.ErrEngineRetired):
		a.fail(adm, err)
		return
	case errors.Is(err, sobject.ErrMountReloading):
		// Nothing was written, and the mount writes nothing more.
		a.stopWrites()
		a.fail(adm, errors.Wrap(world.ErrEngineRetired, err.Error()))
		return
	case err != nil:
		a.fail(adm, err)
		return
	case adm.op == nil:
		a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
		return
	}

	// Reconcile the durable position against checkpoint coverage proof.
	var outcome coverOutcome
	var installedHead bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Retain coverage proof and check the installed checkpoint.
		adm.pos = pos
		outcome = a.coverLocked(adm)
		installedHead = outcome == coverApplied && a.acceptHeight >= a.cover.height
	})
	switch {
	case outcome == coverRefused:
		a.decideCovered([]*spaceAdmission{adm}, nil)
	case outcome == coverUnknown:
		a.decideCovered(nil, []*spaceAdmission{adm})
	case outcome == coverApplied && installedHead:
		a.decide([]*spaceAdmission{adm}, world.Accepted, "", nil)
	}
}

// Acknowledge waits for a queued acknowledgment after all admitted operations.
func (a *Adapter) Acknowledge(ctx context.Context) error {
	_, err := a.enqueue(nil).WaitDecided(ctx)
	return err
}

// stopWrites fences the serial queue and write gate after an unknown outcome
// or mount reload. Later writes stay unsent until the mount ends, so settlement
// cannot include writes after the unknown. ReloadFenceOff retains the previous
// behavior, allowing those later writes until reload ends the run.
func (a *Adapter) stopWrites() {
	a.queue.stop(world.ErrEngineRetired)
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !a.reloading {
			a.reloading = true
			broadcast()
		}
	})
}

// fail ends adm with err: its operation never entered the order.
func (a *Adapter) fail(adm *spaceAdmission, err error) {
	a.decide([]*spaceAdmission{adm}, world.Undecided, "", err)
}

// decide removes undecided admissions, recomputes the writer head and wakes
// their waiters after recording their outcomes at the installed head.
func (a *Adapter) decide(adms []*spaceAdmission, decision world.Decision, reason string, err error) {
	// Record the decisions and recompute the writer head.
	var done []*spaceAdmission
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, adm := range adms {
			if adm.state == admissionDecided {
				continue
			}
			// Every decision names the reportable head, the one WatchHead
			// reports: a.head may lead it before its retained roots are
			// held. An Accepted decision follows the acceptHeight that
			// reportable moves with, and a superseded committer waits for
			// its engine to publish the head named here, so naming a head
			// the watch never reports would hold that commit until its
			// durability budget ran out.
			head := a.reportable
			if decision == world.Accepted && err == nil && adm.candidate.ConfirmDurable != nil {
				adm.candidate.ConfirmDurable(head)
			}
			adm.state, adm.decision, adm.reason, adm.err, adm.head = admissionDecided, decision, reason, err, head
			if decision == world.Accepted && !adm.abandoned && !adm.candidate.Root.GetEmpty() {
				if a.accepted == nil {
					a.accepted = make(map[*spaceAdmission]struct{})
				}
				a.accepted[adm] = struct{}{}
			}
			a.settleDecidedLocked(adm)
			done = append(done, adm)
		}

		// Drop them from pending in one pass, however many a head install
		// decides, since writers and readers wait for this lock. Only decide
		// makes an admission decided, so pending held no other decided one.
		if len(done) != 0 {
			a.pending = slices.DeleteFunc(a.pending, func(o *spaceAdmission) bool { return o.state == admissionDecided })
		}
		a.writer = a.writerHeadLocked()
	})

	// Wake the waiters.
	for _, adm := range done {
		close(adm.done)
	}
}

// writerHeadLocked returns the last pending candidate's head or the installed
// head. The caller holds bcast.
func (a *Adapter) writerHeadLocked() world.Head {
	if c := a.writerAdmissionLocked().getCandidate(); c != nil {
		return world.Head{Root: c.Root, Seqno: c.Seqno}
	}
	return a.head
}

// writerAdmissionLocked finds the last pending candidate, or nil for the
// installed head. The caller holds bcast.
func (a *Adapter) writerAdmissionLocked() *spaceAdmission {
	for _, adm := range slices.Backward(a.pending) {
		if adm.getCandidate() != nil {
			return adm
		}
	}
	return nil
}
