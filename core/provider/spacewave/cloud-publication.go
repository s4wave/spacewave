package provider_spacewave

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
)

// cloudOpsBodyLimit is the largest operations request body the cloud accepts.
const cloudOpsBodyLimit = 256 << 10

// cloudControlBodyLimit is the largest control request body the cloud accepts.
const cloudControlBodyLimit = 1 << 20

// retainPublication commits accepted state and its cloud obligation atomically:
// the operations and control messages the write added, and the checkpoint when
// it changed. The caller holds acceptMu. No watched local success precedes
// this transaction. A failed persist returns sobject.ErrStateWriteUnknown and
// ends the host, as persistUnknown describes.
func (h *cloudSOHost) retainPublication(ctx context.Context, state *sobject.SOState, added *api.PendingSOPublication, checkpoint bool) error {
	// Reject an operation or control message that exceeds the cloud request
	// limit.
	for _, op := range added.GetOperations() {
		if (&api.PostOpsRequest{Operations: []*sobject.SOOperation{op}}).SizeVT() > cloudOpsBodyLimit {
			return errors.New("operation exceeds the cloud request limit")
		}
	}
	for _, msg := range added.GetControl() {
		if (&api.SOControlBatch{Control: []*sobject.SOControlMessage{msg}}).SizeVT() > cloudControlBodyLimit {
			return errors.New("control message exceeds the cloud request limit")
		}
	}

	// Fence the local block store before recording the obligation. The
	// lane path then reads the upload queue's last sequence, which bounds
	// every block the fenced write queued.
	var deps *api.PublicationDeps
	if h.syncer != nil {
		fenced, err := h.syncer.upper.Sync(ctx)
		if err != nil {
			return err
		}
		if !fenced {
			return errors.New("local block store has no durability fence")
		}
		if h.syncer.publicationLanes() {
			mark, err := h.syncer.uploadWatermark(ctx)
			if err != nil {
				return err
			}
			deps = mark.deps()
		}
	}
	cache := h.buildVerifiedStateCache()
	if cache == nil || h.persistVerifiedStateCache == nil {
		return errors.New("local publication requires durable verified state")
	}

	// Extend the pending publication with the added work or new checkpoint.
	// The lane path records each as its own obligation and never lets the
	// local checkpoint drop pending operations.
	pending := cache.GetPendingPublication()
	var next *sobject.SOCheckpoint
	if checkpoint {
		next = state.GetCheckpoint()
	}
	switch {
	case h.syncer.publicationLanes():
		pending = retainLanes(pending, added, next, deps, h.nextLaneID)
	default:
		if pending == nil {
			pending = &api.PendingSOPublication{FirstPendingUnixMilli: time.Now().UnixMilli()}
		}
		pending.Operations = append(pending.Operations, cloneVTSlice(added.GetOperations())...)
		pending.Control = append(pending.Control, cloneVTSlice(added.GetControl())...)
		if next != nil {
			pending.Checkpoint = next.CloneVT()
			if err := dropCoveredOperations(h.soID, pending); err != nil {
				return err
			}
		}
	}
	cache.PeerState = state.Clone()
	cache.PendingPublication = pending

	// Persist the accepted state and its obligation together. A failed
	// persist may have committed, so its outcome is unknown.
	if err := h.persistVerifiedStateCache(ctx, cache, nil); err != nil {
		return h.persistUnknown(err)
	}
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		h.peerState = cache.PeerState
		h.pending = pending
		h.setAcceptedState(state)
		broadcast()
	})
	if h.syncer != nil {
		h.syncer.setPublication(h, pending)
	}
	return nil
}

// pendingPublication snapshots durable work before its block flush begins.
func (h *cloudSOHost) pendingPublication() *api.PendingSOPublication {
	var pending *api.PendingSOPublication
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { pending = h.pending.CloneVT() })
	return pending
}

// publishCheckpoint sends only work captured before the corresponding block
// fence. Newer local writes keep their own obligation through acknowledgment.
// sentAt is when sent was snapshotted: the work left pending arrived after
// sentAt, so sentAt becomes that work's first pending time, which never delays
// the pending work.
func (h *cloudSOHost) publishCheckpoint(ctx context.Context, sent *api.PendingSOPublication, sentAt time.Time) error {
	// A nil publication has nothing to send.
	if sent == nil {
		return nil
	}

	// Publish an authorized checkpoint before the operation batch.
	var config *sobject.SharedObjectConfig
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { config = h.verifiedConfig.CloneVT() })
	if config == nil {
		return sobject.ErrConfigHistoryUnavailable
	}
	if sent.GetCheckpoint() != nil {
		if _, err := sent.GetCheckpoint().ValidateAuthority(h.soID, config); err != nil {
			return err
		}
		if err := h.client.PostCheckpoint(ctx, h.soID, sent.GetCheckpoint()); err != nil {
			return err
		}
	}

	// Post the signed operations, then the control messages.
	if err := h.postOperations(ctx, sent.GetOperations()); err != nil {
		return err
	}
	if err := h.postControl(ctx, sent.GetControl()); err != nil {
		return err
	}

	// A lost acknowledgment leaves the same signed request available for retry.
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()
	cache := h.buildVerifiedStateCache()
	if cache == nil || h.persistVerifiedStateCache == nil {
		return sobject.ErrConfigHistoryUnavailable
	}

	// Remove acknowledged work from the durable pending publication.
	pending := cache.GetPendingPublication()
	if pending == nil {
		return nil
	}
	if pending.GetCheckpoint().EqualVT(sent.GetCheckpoint()) {
		pending.Checkpoint = nil
	}
	pending.Operations = deleteSent(pending.Operations, sent.Operations)
	pending.Control = deleteSent(pending.Control, sent.Control)
	if pending.GetCheckpoint() == nil && len(pending.Operations) == 0 && len(pending.Control) == 0 {
		pending = nil
	} else {
		pending.FirstPendingUnixMilli = max(pending.GetFirstPendingUnixMilli(), sentAt.UnixMilli())
	}
	cache.PendingPublication = pending

	// Persist the reduced obligation and update the host state.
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

// postOperations posts signed operations in bounded batches. Pending
// operations are held in the order they were written, so each follows its
// author's previous operation.
func (h *cloudSOHost) postOperations(ctx context.Context, ops []*sobject.SOOperation) error {
	var batch []*sobject.SOOperation
	for _, operation := range ops {
		candidate := append(batch, operation)
		if len(candidate) > 50 || (&api.PostOpsRequest{Operations: candidate}).SizeVT() > cloudOpsBodyLimit {
			if err := h.client.PostOps(ctx, h.soID, batch); err != nil {
				return err
			}
			batch = nil
		}
		batch = append(batch, operation)
	}
	if len(batch) == 0 {
		return nil
	}
	return h.client.PostOps(ctx, h.soID, batch)
}

// postControl posts control messages in bounded batches. The cloud skips a
// message of a decision that closed meanwhile.
func (h *cloudSOHost) postControl(ctx context.Context, msgs []*sobject.SOControlMessage) error {
	var control []*sobject.SOControlMessage
	for _, msg := range msgs {
		candidate := append(control, msg)
		if (&api.SOControlBatch{Control: candidate}).SizeVT() > cloudControlBodyLimit {
			if err := h.client.PostControl(ctx, h.soID, control); err != nil {
				return err
			}
			control = nil
		}
		control = append(control, msg)
	}
	if len(control) == 0 {
		return nil
	}
	return h.client.PostControl(ctx, h.soID, control)
}

// deleteSent removes from pending each message that sent holds, comparing
// their encodings in one pass over each slice. A message that does not encode
// stays pending: equal encodings imply equal messages, so the comparison never
// drops a message that was not sent.
func deleteSent[T interface{ MarshalVT() ([]byte, error) }](pending, sent []T) []T {
	// Index the sent encodings.
	sentKeys := make(map[string]struct{}, len(sent))
	for _, msg := range sent {
		if b, err := msg.MarshalVT(); err == nil {
			sentKeys[string(b)] = struct{}{}
		}
	}

	// Drop each pending message whose encoding was sent.
	return slices.DeleteFunc(pending, func(msg T) bool {
		b, err := msg.MarshalVT()
		return err == nil && hasKey(sentKeys, string(b))
	})
}

// publicationDue is a host's pending publication as the scheduler sees it.
type publicationDue struct {
	// first is when the oldest pending work was retained.
	first time.Time
	// ops is set when the publication holds operations, which are due at once.
	ops bool
}

// setPublication projects durable obligations into the existing sync scheduler.
func (s *syncController) setPublication(h *cloudSOHost, pending *api.PendingSOPublication) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if pending == nil {
			delete(s.publications, h)
		} else {
			if s.publications == nil {
				s.publications = make(map[*cloudSOHost]publicationDue)
			}
			s.publications[h] = publicationDue{
				first: time.UnixMilli(pending.GetFirstPendingUnixMilli()),
				ops:   len(pending.GetOperations()) != 0 || len(pending.GetLanes().GetBatches()) != 0,
			}
		}
		if s.telemetry != nil {
			s.telemetry.SetPendingPublications(s.resourceID, len(s.publications))
		}
		broadcast()
	})
}

// flushCheckpoint runs under flushMtx. Snapshotting publications before blocks
// prevents a concurrent edit from publishing state whose blocks missed this
// flush. A flush that held back a corrupt dirty block returns a *heldError
// and, like any other flush failure, publishes nothing.
func (s *syncController) flushCheckpoint(ctx context.Context, orderBlocks bool) (retErr error) {
	// Record sync errors in telemetry for the resource.
	if s.telemetry != nil {
		defer func() { s.telemetry.RecordError(s.resourceID, retErr) }()
	}

	// Hold the linked lane's pushes until the flush ends.
	if s.linked != nil {
		defer s.linked.startFlush()()
	}

	// The lane path posts each obligation on its own receipt.
	if s.publicationLanes() {
		return s.flushLanes(ctx, orderBlocks)
	}

	// Snapshot each host's pending publication before flushing blocks.
	var hosts []*cloudSOHost
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for host := range s.publications {
			hosts = append(hosts, host)
		}
	})

	// Snapshot each host's durable obligation.
	sentAt := time.Now()
	pending := make([]*api.PendingSOPublication, len(hosts))
	for i, host := range hosts {
		pending[i] = host.pendingPublication()
	}
	held, err := s.flush(ctx, orderBlocks)
	if err != nil {
		return err
	}

	// Publish each host's checkpoint after its blocks are durable.
	// Invariant: a checkpoint is published only when every block it reaches
	// is on the remote, except the chunks of linked files, which the linked
	// lane uploads on its own while their files serve them. A store that
	// holds a corrupt dirty block publishes nothing new while it holds that
	// block, and says so.
	if held != 0 {
		return s.held(held)
	}
	for i, host := range hosts {
		// A closed host leaves its sent work pending in the cache, where the
		// next mount publishes it again.
		if err := host.publishCheckpoint(ctx, pending[i], sentAt); err != nil && !errors.Is(err, errHostClosed) {
			return err
		}
	}
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.compactDue = true
		broadcast()
	})
	return nil
}

// acceptCloudSnapshot keeps the cloud cursor paired with its authenticated
// base, while preserving a newer peer checkpoint and operations the cloud does
// not hold yet. The caller holds acceptMu and has verified the cloud state and
// changelog progression.
func (h *cloudSOHost) acceptCloudSnapshot(ctx context.Context, cloud *sobject.SOState, sequence uint64) error {
	// Select the higher checkpoint between the cloud snapshot and the accepted
	// state.
	previous := h.stateCtr.GetValue()
	cloudCheckpoint, err := cloud.GetCheckpointInner()
	if err != nil {
		return err
	}
	previousCheckpoint, err := previous.GetCheckpointInner()
	if err != nil {
		return err
	}
	next, other := cloud.Clone(), previous
	switch {
	case previousCheckpoint.GetHeight() > cloudCheckpoint.GetHeight():
		next, other = h.stateWithVerifiedConfig(previous, cloud.GetConfig()), cloud
	case previousCheckpoint != nil && previousCheckpoint.GetHeight() == cloudCheckpoint.GetHeight() &&
		!previous.GetCheckpoint().EqualVT(cloud.GetCheckpoint()):
		return errors.New("cloud checkpoint conflicts with accepted peer checkpoint")
	}

	// Union the operation sets, the sequences and the control messages.
	// Whatever the selected checkpoint and config close drops out.
	for _, op := range other.GetOps() {
		if _, err := next.AddOperation(h.soID, op); err != nil {
			return errors.Wrap(err, "merge operation")
		}
	}
	for _, record := range other.GetSequence() {
		if _, err := next.AddSequence(h.soID, record); err != nil {
			return errors.Wrap(err, "merge sequence")
		}
	}
	next.MergeControlMessages(h.soID, other.GetControlMessages())

	// The lane path supersedes only what the verified cloud checkpoint
	// covers; the whole-queue path also drops what a newer local checkpoint
	// covers.
	pending := h.pendingPublication()
	switch {
	case pending.GetLanes() != nil:
		if err := supersedeCovered(h.soID, pending.Lanes, cloud.GetCheckpoint()); err != nil {
			return err
		}
		if lanesEmpty(pending.GetLanes()) {
			pending = nil
		}
	case pending != nil:
		if err := dropCoveredOperations(h.soID, &api.PendingSOPublication{Checkpoint: next.GetCheckpoint(), Operations: pending.GetOperations()}); err != nil {
			return err
		}
	}

	// Persist the accepted state and its obligation to the verified cache.
	cache := h.buildVerifiedStateCache()
	if cache != nil && h.persistVerifiedStateCache != nil {
		cache.PendingPublication = pending
		cache.PeerState = next.Clone()
		cache.CloudState = cloud.Clone()
		cache.CloudSequence = sequence
		if err := h.persistVerifiedStateCache(ctx, cache, nil); err != nil {
			return err
		}
	}

	// Publish the accepted state and detect a config chain change.
	var configChanged bool
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Commit the accepted state, cursor, and obligation into the host.
		h.pending = pending
		h.peerState = next.Clone()
		h.cloudState = cloud.Clone()
		h.lastSeqno = sequence
		h.initialStateErr = nil

		// Detect a config chain change for downstream reactions.
		configHash := cloud.GetConfig().GetConfigChainHash()
		configChanged = len(configHash) != 0 && !bytes.Equal(configHash, h.lastConfigChainHash)
		h.setAcceptedState(next)
		broadcast()
	})
	if configChanged {
		h.triggerConfigChanged()
	}
	return nil
}

// dropCoveredOperations removes the pending operations that the pending
// checkpoint covers.
func dropCoveredOperations(sharedObjectID string, pending *api.PendingSOPublication) error {
	// Drop the operations the checkpoint covers.
	checkpoint, err := pending.GetCheckpoint().UnmarshalInner()
	if err != nil || checkpoint == nil {
		return err
	}
	set := sobject.NewSOOperationSet(sharedObjectID, checkpoint)
	pending.Operations = slices.DeleteFunc(pending.Operations, func(op *sobject.SOOperation) bool {
		inner, err := op.UnmarshalInner()
		return err == nil && set.Covers(inner.GetPeerId(), inner.GetNonce())
	})
	return nil
}

// publishConfigChange posts a signed configuration change with the state it
// changes through the cloud config-state transaction, then accepts the result.
// prev is the state held under the write lock and next is that state after the
// change. The caller holds writeMu.
func (h *cloudSOHost) publishConfigChange(ctx context.Context, prev, next *sobject.SOState, entry *sobject.SOConfigChange) error {
	// Settle accepted local work so the cloud holds the locked state. A
	// held store fails here and the change is refused, as every other
	// publication of the store is while it holds a corrupt block.
	if h.syncer != nil {
		if err := h.syncer.FlushNow(ctx); err != nil {
			return errors.Wrap(err, "flush pending publication")
		}
	}

	// Carry a changed current key epoch and changed invites.
	var epochs []*sobject.SOKeyEpoch
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { epochs = cloneVTSlice(h.keyEpochs) })
	current := currentEpochWithFallback(prev, epochs)
	var epoch *sobject.SOKeyEpoch
	if nextEpoch := next.CurrentKeyEpoch(); !nextEpoch.EqualVT(prev.CurrentKeyEpoch()) {
		epoch = nextEpoch.CloneVT()
	}
	var invites []*sobject.SOInvite
	if !slices.EqualFunc(prev.GetInvites(), next.GetInvites(), (*sobject.SOInvite).EqualVT) {
		invites = cloneVTSlice(next.GetInvites())
	}

	// Recover the read key from the local grant.
	grant := current.FindGrant(h.peerID.String())
	if grant == nil {
		return errors.New("local grant not found")
	}
	grantInner, err := grant.DecryptInnerData(h.privKey, h.soID)
	if err != nil {
		return errors.Wrap(err, "decrypt local grant")
	}

	// Seal the read key for each entity of the next configuration.
	cfg, err := configWithConfigChangeHash(entry)
	if err != nil {
		return err
	}
	keyEpoch := current.GetEpoch()
	if epoch != nil {
		keyEpoch = epoch.GetEpoch()
	}
	envelopes, err := buildSORecoveryEnvelopes(ctx, h.client, h.soID, cfg, keyEpoch, grantInner)
	if err != nil {
		return errors.Wrap(err, "build recovery envelopes")
	}

	// Commit the change, then accept it. A conflict means another writer,
	// such as another voter applying the same decision, advanced the head
	// first.
	entryData, err := entry.MarshalVT()
	if err != nil {
		return err
	}
	if err := h.client.PostConfigState(ctx, h.soID, entryData, invites, epoch, envelopes); err != nil {
		var ce *cloudError
		if errors.As(err, &ce) && ce.StatusCode == 409 {
			return fmt.Errorf("%w: %w", sobject.ErrConfigChainHeadMismatch, err)
		}
		return err
	}
	return h.applyConfigMutation(ctx, entry, invites, epoch)
}
