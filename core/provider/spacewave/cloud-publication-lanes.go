package provider_spacewave

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/kvtx"
)

// The lane path publishes each obligation once its own bytes are in the
// cloud. An obligation is one accepted write's operations and control
// messages (the operation lane) or the newest local checkpoint (the checkpoint
// lane). CloudPublicationLanes.tla models the lifecycle:
//
//	Retained               stored without Deps, as migrated work is
//	ResolvingDependencies  the pass derives Deps and reads the upload watermark
//	WaitingForBytes        the upload queue still holds an insertion at or
//	                       below the obligation's fence
//	Ready                  every block the work references is in the cloud
//	Publishing             posted and not yet acknowledged; a restart returns
//	                       it to its stored state and the same signed work is
//	                       posted again
//	Acknowledged           removed from its lane by its own acknowledgment
//	Superseded             an operation removed because a checkpoint the
//	                       cloud accepted covers it
//
// Invariants:
//   - Bytes before references: an obligation is posted only when the upload
//     queue it was fenced against holds no insertion at or below its fence.
//     Every block the work references was in the cloud or queued at or below
//     the fence when it was accepted, so its bytes are in the cloud before
//     the cloud sees the reference. A fence names its queue's epoch, and a
//     fence from another epoch never makes work ready. Linked-file chunks
//     keep the linked lane's weaker contract.
//   - An acknowledgment removes only the obligations its request carried,
//     matched by identity, so it never erases work accepted after the send.
//   - A local checkpoint changes only the checkpoint lane. An operation is
//     superseded only by a checkpoint the cloud acknowledged or a verified
//     cloud snapshot's checkpoint.
//   - Unknown dependencies wait: an obligation without Deps is never posted.
//     The pass derives its fence from the queue's last sequence read after it
//     captured the lanes, which bounds every block of the captured work, and
//     stores the fence before it posts anything. A stored fence from another
//     queue epoch was read from a queue that no longer exists, as after the
//     block store's sync state was reset, so the pass logs it and derives it
//     again the same way instead of waiting on it forever. Re-deriving rests
//     on the base path's assumption that every block missing from the cloud
//     is in the current queue.
//   - An obligation's identity is unique among the host's obligations for as
//     long as the host stays mounted, so a pass in flight never matches an
//     obligation accepted after its capture, even after its lane emptied.
//
// Neither lane waits on the other: a checkpoint the cloud refuses leaves the
// operation lane posting. The operation lane is posted as its ready prefix,
// so each operation still follows its author's previous operation. Fences
// grow in acceptance order, so a ready batch is never behind a waiting one
// except behind held blocks.

// obligationState is the stored-state part of an obligation's lifecycle that
// a publication pass derives from its Deps and the upload watermark.
type obligationState int

const (
	// obligationRetained has unknown dependencies.
	obligationRetained obligationState = iota
	// obligationWaitingForBytes references blocks still in the upload queue.
	obligationWaitingForBytes
	// obligationReady references only blocks the cloud holds.
	obligationReady
)

// deps returns the dependency descriptor of work accepted before mark.
func (mark uploadWatermark) deps() *api.PublicationDeps {
	return &api.PublicationDeps{UploadFence: mark.last, UploadEpoch: mark.epoch}
}

// fenceCurrent reports whether deps bounds the work against the queue of
// epoch. A fence of zero was read before its queue assigned any sequence, so
// the work's bytes were in the cloud at acceptance under every epoch.
func fenceCurrent(deps *api.PublicationDeps, epoch uint64) bool {
	return deps != nil && (deps.GetUploadFence() == 0 || deps.GetUploadEpoch() == epoch)
}

// depsState returns the state of an obligation with deps under mark. A fence
// from another queue epoch is as unknown as no fence.
func depsState(deps *api.PublicationDeps, mark uploadWatermark) obligationState {
	switch {
	case !fenceCurrent(deps, mark.epoch):
		return obligationRetained
	case deps.GetUploadFence() >= mark.low:
		return obligationWaitingForBytes
	default:
		return obligationReady
	}
}

// publicationToLanes converts a whole-queue publication into lanes. It keeps
// every operation and control message in one batch, moves the checkpoint into
// its own lane, and leaves both without Deps so they wait until a pass derives
// them. next assigns each new obligation's identity. It returns p unchanged
// when p holds no aggregate work.
func publicationToLanes(p *api.PendingSOPublication, next func() uint64) *api.PendingSOPublication {
	// Keep a publication with no aggregate work as it is.
	if p == nil || (p.GetCheckpoint().SizeVT() == 0 && len(p.GetOperations()) == 0 && len(p.GetControl()) == 0) {
		return p
	}

	// Append the aggregate after any lane work, keeping a lane checkpoint.
	lanes := p.GetLanes().CloneVT()
	if lanes == nil {
		lanes = &api.PublicationLanes{}
	}
	if len(p.GetOperations()) != 0 || len(p.GetControl()) != 0 {
		lanes.Batches = append(lanes.Batches, &api.PublicationBatch{
			Id:         next(),
			Operations: cloneVTSlice(p.GetOperations()),
			Control:    cloneVTSlice(p.GetControl()),
		})
	}
	if p.GetCheckpoint().SizeVT() != 0 && lanes.GetCheckpoint().SizeVT() == 0 {
		lanes.Checkpoint = &api.PublicationCheckpoint{Id: next(), Checkpoint: p.GetCheckpoint().CloneVT()}
	}
	return &api.PendingSOPublication{FirstPendingUnixMilli: p.GetFirstPendingUnixMilli(), Lanes: lanes}
}

// publicationFromLanes converts lanes back into the whole-queue aggregate,
// keeping every operation and control message in lane order and the lane
// checkpoint. It returns p unchanged when p has no lanes.
func publicationFromLanes(p *api.PendingSOPublication) *api.PendingSOPublication {
	// Keep a publication without lanes as it is.
	lanes := p.GetLanes()
	if lanes == nil {
		return p
	}

	// Append each batch after any aggregate work.
	out := &api.PendingSOPublication{
		Checkpoint:            p.GetCheckpoint().CloneVT(),
		Operations:            cloneVTSlice(p.GetOperations()),
		Control:               cloneVTSlice(p.GetControl()),
		FirstPendingUnixMilli: p.GetFirstPendingUnixMilli(),
	}
	for _, batch := range lanes.GetBatches() {
		out.Operations = append(out.Operations, cloneVTSlice(batch.GetOperations())...)
		out.Control = append(out.Control, cloneVTSlice(batch.GetControl())...)
	}
	if out.Checkpoint == nil {
		out.Checkpoint = lanes.GetCheckpoint().GetCheckpoint().CloneVT()
	}
	if out.Checkpoint.SizeVT() == 0 && len(out.Operations) == 0 && len(out.Control) == 0 {
		return nil
	}
	return out
}

// maxLaneID returns the highest obligation identity lanes hold.
func maxLaneID(lanes *api.PublicationLanes) uint64 {
	id := lanes.GetCheckpoint().GetId()
	for _, batch := range lanes.GetBatches() {
		id = max(id, batch.GetId())
	}
	return id
}

// lanesEmpty reports whether lanes hold no obligation.
func lanesEmpty(lanes *api.PublicationLanes) bool {
	return lanes.GetCheckpoint().SizeVT() == 0 && len(lanes.GetBatches()) == 0
}

// supersedeCovered removes from lanes the operations that checkpoint covers,
// and each batch left with no work. The caller passes only a checkpoint the
// cloud accepted.
func supersedeCovered(sharedObjectID string, lanes *api.PublicationLanes, checkpoint *sobject.SOCheckpoint) error {
	// Index the operations the checkpoint covers.
	inner, err := checkpoint.UnmarshalInner()
	if err != nil || inner == nil {
		return err
	}
	set := sobject.NewSOOperationSet(sharedObjectID, inner)

	// Drop covered operations and the batches they empty.
	for _, batch := range lanes.GetBatches() {
		batch.Operations = slices.DeleteFunc(batch.Operations, func(op *sobject.SOOperation) bool {
			inner, err := op.UnmarshalInner()
			return err == nil && set.Covers(inner.GetPeerId(), inner.GetNonce())
		})
	}
	lanes.Batches = slices.DeleteFunc(lanes.Batches, func(batch *api.PublicationBatch) bool {
		return len(batch.GetOperations()) == 0 && len(batch.GetControl()) == 0
	})
	return nil
}

// retainLanes appends the work a local write added to the lanes of pending,
// each obligation with deps and an identity from next. A changed checkpoint
// replaces the checkpoint lane and leaves the operation lane alone.
func retainLanes(
	pending *api.PendingSOPublication,
	added *api.PendingSOPublication,
	checkpoint *sobject.SOCheckpoint,
	deps *api.PublicationDeps,
	next func() uint64,
) *api.PendingSOPublication {
	// Start a publication whose first deadline is now.
	if pending == nil {
		pending = &api.PendingSOPublication{FirstPendingUnixMilli: time.Now().UnixMilli()}
	}
	if pending.Lanes == nil {
		pending.Lanes = &api.PublicationLanes{}
	}
	lanes := pending.Lanes

	// Record each obligation with its identity and dependency fence.
	if len(added.GetOperations()) != 0 || len(added.GetControl()) != 0 {
		batch := &api.PublicationBatch{
			Id:         next(),
			Operations: cloneVTSlice(added.GetOperations()),
			Control:    cloneVTSlice(added.GetControl()),
		}
		if deps != nil {
			batch.DepsPresence = &api.PublicationBatch_Deps{Deps: deps.CloneVT()}
		}
		lanes.Batches = append(lanes.Batches, batch)
	}
	if checkpoint != nil {
		ck := &api.PublicationCheckpoint{
			Id:         next(),
			Checkpoint: checkpoint.CloneVT(),
		}
		if deps != nil {
			ck.DepsPresence = &api.PublicationCheckpoint_Deps{Deps: deps.CloneVT()}
		}
		lanes.Checkpoint = ck
	}
	if lanesEmpty(lanes) {
		return nil
	}
	return pending
}

// publishLanes posts the ready obligations of snap, the host's lanes captured
// before the pass flushed blocks. derived is the upload watermark read after
// snap, and mark is the watermark read after the flush. The
// checkpoint goes first, so its acknowledgment can supersede the operations
// it covers before they are posted, but its failure does not hold the
// operation lane: the pass still posts the ready operations and then returns
// the checkpoint's error. The caller holds flushMtx, so no other pass posts
// this host's work meanwhile.
func (h *cloudSOHost) publishLanes(ctx context.Context, snap *api.PendingSOPublication, derived, mark uploadWatermark, sentAt time.Time) error {
	// A host without lanes has nothing to post.
	lanes := snap.GetLanes()
	if lanes == nil {
		return nil
	}

	// Store a fence for every captured obligation that lacks a usable one.
	if err := h.resolveDeps(ctx, lanes, derived); err != nil {
		return err
	}

	// Post each lane, the checkpoint first.
	ckErr := h.publishCheckpointLane(ctx, lanes.GetCheckpoint(), mark, sentAt)
	if err := h.publishOperationLane(ctx, mark, sentAt); err != nil {
		return err
	}
	return ckErr
}

// resolveDeps stores derived as the Deps of each obligation of lanes whose
// fence is unknown or from another queue epoch, before anything posts, and
// updates lanes to match. derived was read after lanes was captured, so its
// last sequence bounds every block the captured work queued. A fence from
// another epoch was read from a queue that no longer exists; deriving it
// again leaves the work waiting on everything the current queue holds, as
// migrated work does. Only the captured obligations change, by identity: an
// obligation accepted after the capture keeps its own fence.
func (h *cloudSOHost) resolveDeps(ctx context.Context, lanes *api.PublicationLanes, derived uploadWatermark) error {
	// Collect the captured obligations without a usable fence.
	stale := make(map[uint64]struct{})
	var reset int
	visit := func(id uint64, deps *api.PublicationDeps) {
		if !fenceCurrent(deps, derived.epoch) {
			stale[id] = struct{}{}
			if deps != nil {
				reset++
			}
		}
	}
	if ck := lanes.GetCheckpoint(); ck.SizeVT() != 0 {
		visit(ck.GetId(), ck.GetDeps())
	}
	for _, batch := range lanes.GetBatches() {
		visit(batch.GetId(), batch.GetDeps())
	}
	if len(stale) == 0 {
		return nil
	}
	if reset != 0 {
		h.le.WithField("obligations", reset).WithField("upload-last-sequence", derived.last).
			Warn("publication fence names a reset upload queue, deriving it from the current queue")
	}

	// Store the derived fence, then apply it to the captured lanes.
	derive := func(lanes *api.PublicationLanes) error {
		if ck := lanes.GetCheckpoint(); ck.SizeVT() != 0 {
			if _, ok := stale[ck.GetId()]; ok {
				ck.DepsPresence = &api.PublicationCheckpoint_Deps{Deps: derived.deps()}
			}
		}
		for _, batch := range lanes.GetBatches() {
			if _, ok := stale[batch.GetId()]; ok {
				batch.DepsPresence = &api.PublicationBatch_Deps{Deps: derived.deps()}
			}
		}
		return nil
	}
	if err := h.updateLanes(ctx, time.Time{}, derive); err != nil {
		return err
	}
	return derive(lanes)
}

// publishCheckpointLane posts ck, the captured checkpoint obligation, once it
// is ready, then removes it if the lane still holds it and supersedes the
// operations it covers.
func (h *cloudSOHost) publishCheckpointLane(ctx context.Context, ck *api.PublicationCheckpoint, mark uploadWatermark, sentAt time.Time) error {
	// Skip an absent or waiting checkpoint.
	if ck == nil || depsState(ck.GetDeps(), mark) != obligationReady {
		return nil
	}

	// Check the checkpoint against the verified config, then post it.
	var config *sobject.SharedObjectConfig
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { config = h.verifiedConfig.CloneVT() })
	if config == nil {
		return sobject.ErrConfigHistoryUnavailable
	}
	if _, err := ck.GetCheckpoint().ValidateAuthority(h.soID, config); err != nil {
		return err
	}
	if err := h.client.PostCheckpoint(ctx, h.soID, ck.GetCheckpoint()); err != nil {
		return err
	}
	return h.updateLanes(ctx, sentAt, func(lanes *api.PublicationLanes) error {
		if lanes.GetCheckpoint().GetId() == ck.GetId() {
			lanes.Checkpoint = nil
		}
		return supersedeCovered(h.soID, lanes, ck.GetCheckpoint())
	})
}

// publishOperationLane posts the ready prefix of the host's operation lane as
// it stands now and removes exactly the posted batches by identity.
func (h *cloudSOHost) publishOperationLane(ctx context.Context, mark uploadWatermark, sentAt time.Time) error {
	// Select the ready prefix.
	var sent []*api.PublicationBatch
	for _, batch := range h.pendingPublication().GetLanes().GetBatches() {
		if depsState(batch.GetDeps(), mark) != obligationReady {
			break
		}
		sent = append(sent, batch)
	}
	if len(sent) == 0 {
		return nil
	}

	// Post the operations, then the control messages, of the selected batches.
	var ops []*sobject.SOOperation
	var control []*sobject.SOControlMessage
	for _, batch := range sent {
		ops = append(ops, batch.GetOperations()...)
		control = append(control, batch.GetControl()...)
	}
	if err := h.postOperations(ctx, ops); err != nil {
		return err
	}
	if err := h.postControl(ctx, control); err != nil {
		return err
	}

	// Remove exactly the acknowledged batches.
	ids := make(map[uint64]struct{}, len(sent))
	for _, batch := range sent {
		ids[batch.GetId()] = struct{}{}
	}
	return h.updateLanes(ctx, sentAt, func(lanes *api.PublicationLanes) error {
		lanes.Batches = slices.DeleteFunc(lanes.Batches, func(batch *api.PublicationBatch) bool {
			_, ok := ids[batch.GetId()]
			return ok
		})
		return nil
	})
}

// updateLanes applies fn to the durable lanes under acceptMu and persists
// the result. A non-zero sentAt is when the acknowledged work was captured:
// the work left pending arrived after it, so it becomes the first pending
// time, which never delays that work.
func (h *cloudSOHost) updateLanes(ctx context.Context, sentAt time.Time, fn func(*api.PublicationLanes) error) error {
	// Serialize with acceptance and read the durable obligation.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()
	cache := h.buildVerifiedStateCache()
	if cache == nil || h.persistVerifiedStateCache == nil {
		return sobject.ErrConfigHistoryUnavailable
	}
	pending := cache.GetPendingPublication()
	if pending.GetLanes().SizeVT() == 0 {
		return nil
	}

	// Apply the change and drop an emptied publication.
	if err := fn(pending.Lanes); err != nil {
		return err
	}
	switch {
	case lanesEmpty(pending.GetLanes()):
		pending = nil
	case !sentAt.IsZero():
		pending.FirstPendingUnixMilli = max(pending.GetFirstPendingUnixMilli(), sentAt.UnixMilli())
	}
	cache.PendingPublication = pending

	// Persist the obligation and update the host state.
	if err := h.persistVerifiedStateCache(ctx, cache, nil); err != nil {
		return err
	}
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		h.pending = pending
		broadcast()
	})
	if h.syncer != nil {
		h.syncer.setPublication(h, pending)
	}
	return nil
}

// flushLanes runs one lane publication pass under flushMtx. It captures each
// host's lanes, reads the queue's last sequence to derive missing fences,
// flushes the queue through the existing upload pipeline, and posts each
// host's obligations whose bytes the watermark after the flush shows in the
// cloud. One host's failure does not hold another's: the pass posts every
// host and returns the first failure. A held corrupt block keeps only the
// obligations at or above it waiting, and the pass returns the held state
// after posting the rest.
func (s *syncController) flushLanes(ctx context.Context, orderBlocks bool) error {
	// Snapshot each host's lanes, then read the queue's last sequence, which
	// bounds every block of the captured work.
	var hosts []*cloudSOHost
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for host := range s.publications {
			hosts = append(hosts, host)
		}
	})
	sentAt := time.Now()
	pending := make([]*api.PendingSOPublication, len(hosts))
	for i, host := range hosts {
		pending[i] = host.pendingPublication()
	}
	derived, err := s.uploadWatermark(ctx)
	if err != nil {
		return err
	}

	// Upload the queued blocks and read which insertions remain.
	held, err := s.flush(ctx, orderBlocks)
	if err != nil {
		return err
	}
	mark, err := s.uploadWatermark(ctx)
	if err != nil {
		return err
	}

	// Post each host's ready obligations. A closed host leaves its work
	// pending in the cache, where the next mount publishes it again.
	var failed error
	for i, host := range hosts {
		err := host.publishLanes(ctx, pending[i], derived, mark, sentAt)
		if err != nil && !errors.Is(err, errHostClosed) && failed == nil {
			failed = err
		}
	}
	if failed != nil {
		return failed
	}
	if held != 0 {
		return s.held(held)
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.compactDue = true
		broadcast()
	})
	return nil
}

// publicationLanes reports whether the lane path publishes this store's
// SharedObjects. A host without a sync controller keeps the whole-queue form.
func (s *syncController) publicationLanes() bool {
	return s != nil && s.conf.GetPublicationLanes()
}

// uploadWatermark reads the upload queue's positions in one transaction.
func (s *syncController) uploadWatermark(ctx context.Context) (uploadWatermark, error) {
	var mark uploadWatermark
	err := kvtx.RunTransaction(ctx, false,
		func(ctx context.Context) (kvtx.Tx, error) { return s.store.NewTransaction(ctx, false) },
		func(ctx context.Context, tx kvtx.Tx) error {
			var err error
			mark, err = readUploadWatermark(ctx, tx)
			return err
		},
	)
	return mark, errors.Wrap(err, "read upload watermark")
}

// pendingForm converts a stored publication into the form the selected path
// reads. The conversion keeps every operation, control message and checkpoint,
// and the stored form changes only with the next persist of the verified
// state, which writes the whole converted publication in one transaction.
// It raises the host's identity counter above every stored identity first.
func (h *cloudSOHost) pendingForm(p *api.PendingSOPublication) *api.PendingSOPublication {
	h.laneID = max(h.laneID, maxLaneID(p.GetLanes()))
	if h.syncer.publicationLanes() {
		return publicationToLanes(p, h.nextLaneID)
	}
	return publicationFromLanes(p)
}

// nextLaneID returns a new obligation identity. The caller holds acceptMu or
// is hydrating the host.
func (h *cloudSOHost) nextLaneID() uint64 {
	h.laneID++
	return h.laneID
}
