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
//     queue holds no insertion at or below its fence. Every block the work
//     references was in the cloud or queued at or below the fence when it was
//     accepted, so its bytes are in the cloud before the cloud sees the
//     reference. Linked-file chunks keep the linked lane's weaker contract.
//   - An acknowledgment removes only the obligations its request carried,
//     matched by identity, so it never erases work accepted after the send.
//   - A local checkpoint changes only the checkpoint lane. An operation is
//     superseded only by a checkpoint the cloud acknowledged or a verified
//     cloud snapshot's checkpoint.
//   - Unknown dependencies wait: an obligation without Deps is never posted.
//     The pass derives its fence from the queue's last sequence read before
//     the pass, which bounds every block of work accepted before that read,
//     and stores the fence before it posts anything.
//
// The operation lane is posted as its ready prefix, so each operation still
// follows its author's previous operation. Fences grow in acceptance order,
// so a ready batch is never behind a waiting one except behind held blocks.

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

// depsState returns the state of an obligation with deps under mark.
func depsState(deps *api.PublicationDeps, mark uploadWatermark) obligationState {
	switch {
	case deps == nil:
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
// them. It returns p unchanged when p holds no aggregate work.
func publicationToLanes(p *api.PendingSOPublication) *api.PendingSOPublication {
	// Keep a publication with no aggregate work as it is.
	if p == nil || (p.GetCheckpoint() == nil && len(p.GetOperations()) == 0 && len(p.GetControl()) == 0) {
		return p
	}

	// Append the aggregate after any lane work, keeping a lane checkpoint.
	lanes := p.GetLanes().CloneVT()
	if lanes == nil {
		lanes = &api.PublicationLanes{}
	}
	lanes.NextId = max(lanes.GetNextId(), 1)
	if len(p.GetOperations()) != 0 || len(p.GetControl()) != 0 {
		lanes.Batches = append(lanes.Batches, &api.PublicationBatch{
			Id:         lanes.NextId,
			Operations: cloneVTSlice(p.GetOperations()),
			Control:    cloneVTSlice(p.GetControl()),
		})
		lanes.NextId++
	}
	if p.GetCheckpoint() != nil && lanes.GetCheckpoint() == nil {
		lanes.Checkpoint = &api.PublicationCheckpoint{Id: lanes.NextId, Checkpoint: p.GetCheckpoint().CloneVT()}
		lanes.NextId++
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
	if out.Checkpoint == nil && len(out.Operations) == 0 && len(out.Control) == 0 {
		return nil
	}
	return out
}

// lanesEmpty reports whether lanes hold no obligation.
func lanesEmpty(lanes *api.PublicationLanes) bool {
	return lanes.GetCheckpoint() == nil && len(lanes.GetBatches()) == 0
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
// each obligation with fence as its Deps. A changed checkpoint replaces the
// checkpoint lane and leaves the operation lane alone.
func retainLanes(pending *api.PendingSOPublication, added *api.PendingSOPublication, checkpoint *sobject.SOCheckpoint, fence uint64) *api.PendingSOPublication {
	// Start a publication whose first deadline is now.
	if pending == nil {
		pending = &api.PendingSOPublication{FirstPendingUnixMilli: time.Now().UnixMilli()}
	}
	if pending.Lanes == nil {
		pending.Lanes = &api.PublicationLanes{}
	}
	lanes := pending.Lanes
	lanes.NextId = max(lanes.GetNextId(), 1)

	// Record each obligation with its identity and dependency fence.
	if len(added.GetOperations()) != 0 || len(added.GetControl()) != 0 {
		lanes.Batches = append(lanes.Batches, &api.PublicationBatch{
			Id:         lanes.NextId,
			Operations: cloneVTSlice(added.GetOperations()),
			Control:    cloneVTSlice(added.GetControl()),
			Deps:       &api.PublicationDeps{UploadFence: fence},
		})
		lanes.NextId++
	}
	if checkpoint != nil {
		lanes.Checkpoint = &api.PublicationCheckpoint{
			Id:         lanes.NextId,
			Checkpoint: checkpoint.CloneVT(),
			Deps:       &api.PublicationDeps{UploadFence: fence},
		}
		lanes.NextId++
	}
	if lanesEmpty(lanes) {
		return nil
	}
	return pending
}

// publishLanes posts the ready obligations of snap, the host's lanes captured
// before the pass flushed blocks. derived is the upload queue's last sequence
// read before snap, and mark is the watermark read after the flush. The
// checkpoint goes first, so its acknowledgment can supersede the operations
// it covers before they are posted. The caller holds flushMtx, so no other
// pass posts this host's work meanwhile.
func (h *cloudSOHost) publishLanes(ctx context.Context, snap *api.PendingSOPublication, derived uint64, mark uploadWatermark, sentAt time.Time) error {
	// A host without lanes has nothing to post.
	lanes := snap.GetLanes()
	if lanes == nil {
		return nil
	}

	// Store derived Deps for Retained obligations before posting anything.
	if hasUnknownDeps(lanes) {
		err := h.updateLanes(ctx, time.Time{}, func(lanes *api.PublicationLanes) error {
			deriveDeps(lanes, derived)
			return nil
		})
		if err != nil {
			return err
		}
		deriveDeps(lanes, derived)
	}

	// Read the verified config that authorizes the checkpoint.
	var config *sobject.SharedObjectConfig
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { config = h.verifiedConfig.CloneVT() })
	if config == nil {
		return sobject.ErrConfigHistoryUnavailable
	}

	// Post a ready checkpoint and supersede what it covers.
	if ck := lanes.GetCheckpoint(); ck != nil && depsState(ck.GetDeps(), mark) == obligationReady {
		if _, err := ck.GetCheckpoint().ValidateAuthority(h.soID, config); err != nil {
			return err
		}
		if err := h.client.PostCheckpoint(ctx, h.soID, ck.GetCheckpoint()); err != nil {
			return err
		}
		err := h.updateLanes(ctx, sentAt, func(lanes *api.PublicationLanes) error {
			if lanes.GetCheckpoint().GetId() == ck.GetId() {
				lanes.Checkpoint = nil
			}
			lanes.AckedCheckpointId = max(lanes.GetAckedCheckpointId(), ck.GetId())
			return supersedeCovered(h.soID, lanes, ck.GetCheckpoint())
		})
		if err != nil {
			return err
		}
	}

	// Select the ready prefix of the operation lane as it stands now.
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

	// Remove exactly the acknowledged batches by identity.
	ids := make(map[uint64]struct{}, len(sent))
	for _, batch := range sent {
		ids[batch.GetId()] = struct{}{}
	}
	return h.updateLanes(ctx, sentAt, func(lanes *api.PublicationLanes) error {
		lanes.Batches = slices.DeleteFunc(lanes.Batches, func(batch *api.PublicationBatch) bool {
			_, ok := ids[batch.GetId()]
			return ok
		})
		lanes.AckedBatchId = max(lanes.GetAckedBatchId(), sent[len(sent)-1].GetId())
		return nil
	})
}

// hasUnknownDeps reports whether lanes hold a Retained obligation.
func hasUnknownDeps(lanes *api.PublicationLanes) bool {
	if ck := lanes.GetCheckpoint(); ck != nil && ck.GetDeps() == nil {
		return true
	}
	return slices.ContainsFunc(lanes.GetBatches(), func(batch *api.PublicationBatch) bool { return batch.GetDeps() == nil })
}

// deriveDeps gives each Retained obligation the fence derived. Only work
// accepted before derived was read may lack Deps.
func deriveDeps(lanes *api.PublicationLanes, derived uint64) {
	if ck := lanes.GetCheckpoint(); ck != nil && ck.GetDeps() == nil {
		ck.Deps = &api.PublicationDeps{UploadFence: derived}
	}
	for _, batch := range lanes.GetBatches() {
		if batch.GetDeps() == nil {
			batch.Deps = &api.PublicationDeps{UploadFence: derived}
		}
	}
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
	if pending.GetLanes() == nil {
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

// flushLanes runs one lane publication pass under flushMtx. It derives
// unknown Deps from the queue read before the flush, flushes the queue
// through the existing upload pipeline, and posts each host's obligations
// whose bytes the watermark after the flush shows in the cloud. A held
// corrupt block keeps only the obligations at or above it waiting, and the
// pass returns the held state after posting the rest.
func (s *syncController) flushLanes(ctx context.Context, orderBlocks bool) error {
	// Read the queue's last sequence, then snapshot each host's lanes.
	before, err := s.uploadWatermark(ctx)
	if err != nil {
		return err
	}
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
	for i, host := range hosts {
		if err := host.publishLanes(ctx, pending[i], before.last, mark, sentAt); err != nil && !errors.Is(err, errHostClosed) {
			return err
		}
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
func (h *cloudSOHost) pendingForm(p *api.PendingSOPublication) *api.PendingSOPublication {
	if h.syncer.publicationLanes() {
		return publicationToLanes(p)
	}
	return publicationFromLanes(p)
}
