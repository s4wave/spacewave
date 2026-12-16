package provider_spacewave

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/sobject"
)

// The config lane publishes each signed configuration change of a cloud
// Shared Object without holding the local writer across the network.
//
// A change moves through these states, each stored in the verified cache's
// pending_config record except Publishing:
//
//	Preparing    signed under writeMu, which is then released; recovery
//	             envelopes are built and the base compared again on enqueue.
//	Queued       stored with its exact request; waits for the lane work
//	             accepted before it, then posts.
//	Publishing   the post is in flight. Process-local: a stored Queued
//	             change loads as Reconciling, since it may have been sent.
//	Reconciling  the outcome is unknown; the verified config chain decides.
//	Accepted     the accepted state holds the change.
//	Conflict     another change of the base won; nothing was applied.
//	Revoked      the signer lost the authority to post it.
//	Rejected     the cloud refused it as invalid.
//	Gated        the account may not write now, as when it is read-only.
//	OutcomeUnknown  the chain can no longer be read; never posted again.
//
// A change that may have reached the cloud is marked sent. A refusal of a
// change never sent decides it. The cloud refuses a repost of a committed
// change too, by its account gates before the head check, so a refusal of a
// sent change is decided by the verified chain, and by the refusal only when
// the chain holds neither the change nor a rival of its base.
//
// Invariants:
//
//   - A pending change grants nothing. The accepted state, current_config
//     and peer_state change only through acceptConfigMutation or a verified
//     config chain, each in one cache write with the change's settlement.
//   - No remote request runs under writeMu or acceptMu. configMu serializes
//     configuration writers from signing through the decision, and holds
//     neither.
//   - One change is undecided per object. A second waits on configMu, so its
//     base is compared only after the first is decided.
//   - A change that may have reached the cloud is posted again only after
//     the verified chain shows its base still at the head. A stale reply
//     never settles another change: every settlement compares the revision.
//   - A closed host stores nothing, so a commit the cloud makes after the
//     close is settled by the next mount from the chain.
//   - While an undecided change, or one whose outcome is unknown, removes the
//     local peer's write access, the host accepts no new local operation.

const (
	// configRetryMin is the first wait after a failed lane step.
	configRetryMin = time.Second
	// configRetryMax caps the wait between failed lane steps.
	configRetryMax = 5 * time.Second
)

// errConfigOutcomeUnknown is returned for a queued configuration change whose
// outcome the caller cannot learn: its host ended, its context ended, or the
// chain can no longer be read. The cloud may hold the change.
var errConfigOutcomeUnknown = fmt.Errorf("configuration change outcome unknown: %w", sobject.ErrStateWriteUnknown)

// errConfigRevoked is returned for a configuration change the cloud refused
// because the signer lacks the authority to make it.
var errConfigRevoked = errors.New("configuration change refused: signer lacks authority")

// errConfigRejected is returned for a configuration change the cloud refused
// as invalid.
var errConfigRejected = errors.New("configuration change rejected by the cloud")

// errConfigWriteGated is returned for a configuration change the cloud refused
// because the account may not write now. Nothing committed.
var errConfigWriteGated = errors.New("configuration change refused: the account may not write")

// errConfigUnsettled reports a reconcile pass that learned nothing new. The
// lane retries it after a wait.
var errConfigUnsettled = errors.New("configuration change not yet in the verified chain")

// errLocalDeparting refuses a local operation or configuration change while
// a pending configuration change the cloud may hold removes the local peer's
// write access.
var errLocalDeparting = errors.New("local peer is leaving the writers of the shared object")

// configLane reports whether new configuration changes take the config lane.
// The lane needs the write barrier, which keeps an ended host's late settles
// out of the next mount's cache, so it is off while the barrier is.
func (s *syncController) configLane() bool {
	return s != nil && s.conf.GetConfigLane() && !cloudWriteBarrierOff
}

// configUndecided reports whether p is a change still awaiting its outcome.
func configUndecided(p *api.PendingSOConfigPublication) bool {
	switch p.GetPhase() {
	case api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED,
		api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING:
		return p != nil
	default:
		return false
	}
}

// hydratedConfig returns the stored change as the loading host holds it. A
// queued change may have been sent before the process ended, so it loads as
// a sent change reconciling.
func hydratedConfig(p *api.PendingSOConfigPublication) *api.PendingSOConfigPublication {
	p = p.CloneVT()
	if p.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED {
		p.Phase = api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING
		p.Sent = true
	}
	return p
}

// settledConfig returns held moved to phase when it is the undecided change
// revision, and held unchanged otherwise. Every post that leaves a change
// undecided moves it to reconciling, so a reconciling change is sent.
func settledConfig(held *api.PendingSOConfigPublication, revision []byte, phase api.PendingSOConfigPhase) *api.PendingSOConfigPublication {
	// Leave a decided change, or another revision, as held.
	if !configUndecided(held) || !bytes.Equal(held.GetRevision(), revision) {
		return held
	}

	// Move the change to phase, marking it sent when it reconciles.
	next := held.CloneVT()
	next.Phase = phase
	if phase == api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING {
		next.Sent = true
	}
	return next
}

// settleConfigFromChain returns held as the verified chain entries decide it:
// accepted when they hold its revision, a conflict when they hold another
// change of its base, and queued again when a reconciling change's base is
// still their head. Otherwise held is unchanged.
func settleConfigFromChain(held *api.PendingSOConfigPublication, entries []*sobject.SOConfigChange) (*api.PendingSOConfigPublication, error) {
	// Only an undecided change settles.
	if !configUndecided(held) || len(entries) == 0 {
		return held, nil
	}

	// Find the change or a rival of its base, tracking the head.
	var head []byte
	for _, entry := range entries {
		hash, err := sobject.HashSOConfigChange(entry)
		if err != nil {
			return nil, errors.Wrap(err, "hash config chain entry")
		}
		if bytes.Equal(hash, held.GetRevision()) {
			return settledConfig(held, hash, api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED), nil
		}
		if bytes.Equal(entry.GetPreviousHash(), held.GetBaseConfigHash()) {
			return settledConfig(held, held.GetRevision(), api.PendingSOConfigPhase_PendingSOConfigPhase_CONFLICT), nil
		}
		head = hash
	}

	// A base still at the head was never committed, so it may post.
	if held.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING && bytes.Equal(head, held.GetBaseConfigHash()) {
		return settledConfig(held, held.GetRevision(), api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED), nil
	}
	return held, nil
}

// configOutcome returns the caller's result for a decided change.
func configOutcome(phase api.PendingSOConfigPhase) error {
	switch phase {
	case api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED:
		return nil
	case api.PendingSOConfigPhase_PendingSOConfigPhase_CONFLICT:
		return fmt.Errorf("%w: the cloud accepted another change of the base", sobject.ErrConfigChainHeadMismatch)
	case api.PendingSOConfigPhase_PendingSOConfigPhase_REVOKED:
		return errConfigRevoked
	case api.PendingSOConfigPhase_PendingSOConfigPhase_REJECTED:
		return errConfigRejected
	case api.PendingSOConfigPhase_PendingSOConfigPhase_GATED:
		return errConfigWriteGated
	default:
		return errConfigOutcomeUnknown
	}
}

// configPostError maps a config-state post failure: a 409 lost the base to
// another writer.
func configPostError(err error) error {
	if IsCloudErrorStatus(err, 409) {
		return fmt.Errorf("%w: %w", sobject.ErrConfigChainHeadMismatch, err)
	}
	return err
}

// configLane reports whether this host queues new configuration changes on
// the config lane.
func (h *cloudSOHost) configLane() bool {
	return h.syncer.configLane()
}

// setPendingConfigLocked holds p as the pending change. The caller holds
// acceptMu and bcast, or is hydrating the host. With the write barrier off no
// held change is published, so none refuses local operations.
func (h *cloudSOHost) setPendingConfigLocked(p *api.PendingSOConfigPublication) {
	h.pendingConfig = p
	h.configDeparts = !cloudWriteBarrierOff && configMayDepart(p) && configRemovesWriter(p, h.peerID.String())
}

// configMayDepart reports whether the cloud may hold p without the local
// host knowing: p is undecided, or its outcome is unknown. A config chain
// the local peer can no longer read after it posted its own removal most
// likely means the removal committed.
func configMayDepart(p *api.PendingSOConfigPublication) bool {
	return configUndecided(p) || p.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_OUTCOME_UNKNOWN
}

// configRemovesWriter reports whether the change p carries leaves peerID
// unable to write operations.
func configRemovesWriter(p *api.PendingSOConfigPublication, peerID string) bool {
	entry := &sobject.SOConfigChange{}
	if err := entry.UnmarshalVT(p.GetRequest().GetConfigChange()); err != nil {
		return true
	}
	idx := slices.IndexFunc(entry.GetConfig().GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
		return p.GetPeerId() == peerID
	})
	return idx < 0 || !sobject.CanWriteOps(entry.GetConfig().GetParticipants()[idx].GetRole())
}

// heldConfig snapshots the pending change. Held records are replaced, never
// edited, so the snapshot stays valid.
func (h *cloudSOHost) heldConfig() *api.PendingSOConfigPublication {
	var p *api.PendingSOConfigPublication
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { p = h.pendingConfig })
	return p
}

// writePendingConfigLocked persists p as the pending change with the rest of
// the accepted cache, then holds it. The caller holds acceptMu and replaces
// the acceptance version before releasing it.
func (h *cloudSOHost) writePendingConfigLocked(ctx context.Context, p *api.PendingSOConfigPublication) error {
	// Write the whole accepted record with the change.
	cache := h.buildVerifiedStateCache()
	if cache == nil {
		cache = &api.VerifiedSOStateCache{
			PeerState: h.peerState.Clone(), PendingPublication: h.pending.CloneVT(),
			CloudState: h.cloudState.Clone(), CloudSequence: h.lastSeqno,
		}
	}
	cache.PendingConfig = p

	// Persist, then publish the change to waiters.
	if h.persistVerifiedStateCache != nil {
		if err := h.persistVerifiedStateCache(ctx, cache, nil); err != nil {
			return err
		}
	}
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		h.setPendingConfigLocked(p)
		broadcast()
	})
	return nil
}

// settlePendingConfig moves the undecided change revision to phase.
func (h *cloudSOHost) settlePendingConfig(ctx context.Context, revision []byte, phase api.PendingSOConfigPhase) error {
	release, err := h.lockAccept(ctx)
	if err != nil {
		return err
	}
	defer release()
	return h.settleHeldConfig(ctx, true, revision, phase)
}

// settleHeldConfig moves the undecided change revision to phase, ACCEPTED
// when phase is omitted. It does nothing without settle or when another
// change is held. The caller holds acceptMu.
func (h *cloudSOHost) settleHeldConfig(ctx context.Context, settle bool, revision []byte, phase ...api.PendingSOConfigPhase) error {
	// Settle only the held undecided change, and only when asked.
	if !settle {
		return nil
	}
	to := api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED
	if len(phase) != 0 {
		to = phase[0]
	}
	next := settledConfig(h.pendingConfig, revision, to)
	if next == h.pendingConfig {
		return nil
	}
	return h.writePendingConfigLocked(ctx, next)
}

// withConfigWriter serializes a provider configuration writer with the
// others. On the config lane it holds configMu and leaves local operations
// running; otherwise it holds writeMu, as before the lane.
func (h *cloudSOHost) withConfigWriter(ctx context.Context, fn func() error) error {
	// Serialize on writeMu off the lane, on configMu on it.
	if !h.configLane() {
		return h.withWriteLock(ctx, fn)
	}
	release, err := h.configMu.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// commitConfigState publishes a signed configuration change with the state it
// carries and returns once the accepted state holds it.
// Only a change the cloud did not commit returns an error isConfigConflict
// matches.
// On the config lane the caller holds configMu through withConfigWriter.
// Otherwise it posts through cli and accepts the result.
func (h *cloudSOHost) commitConfigState(
	ctx context.Context,
	cli *SessionClient,
	entry *sobject.SOConfigChange,
	invites []*sobject.SOInvite,
	epoch *sobject.SOKeyEpoch,
	envelopes []*sobject.SOEntityRecoveryEnvelope,
) error {
	// Refuse an epoch that outgrows the key epochs a state holds.
	if epoch != nil {
		if err := h.checkKeyEpochRoom(epoch); err != nil {
			return err
		}
	}

	// Build the request the cloud commits atomically.
	entryData, err := entry.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal config change")
	}
	req := &api.PostConfigStateRequest{ConfigChange: entryData, Invites: invites, RecoveryEnvelopes: envelopes}
	if epoch != nil {
		req.KeyEpochPresence = &api.PostConfigStateRequest_KeyEpoch{KeyEpoch: epoch}
	}

	// Queue it on the lane, or post and accept it directly.
	if h.configLane() {
		return h.publishConfig(ctx, entry, req)
	}
	if err := cli.PostConfigStateRequest(ctx, h.soID, req); err != nil {
		return configPostError(err)
	}
	return h.applyConfigMutation(ctx, entry, invites, epoch)
}

// submitConfig is the state host's SubmitConfig. It runs under writeMu with
// base, the state read under it, and next, that state after entry. Off the
// config lane it publishes there, as before the lane. On the lane it reads
// what the change carries and returns a wait that, after writeMu is
// released, builds the recovery envelopes and publishes the change.
func (h *cloudSOHost) submitConfig(ctx context.Context, _ string, base, next *sobject.SOState, entry *sobject.SOConfigChange) (func(context.Context) error, error) {
	if !h.configLane() {
		if err := h.publishConfigChange(ctx, base, next, entry); err != nil {
			return nil, err
		}
		return func(context.Context) error { return nil }, nil
	}

	// Read the key epoch and invites the change carries, and refuse an epoch
	// that outgrows the key epochs a state holds.
	current, epoch, invites := h.configCarried(base, next)
	if epoch != nil {
		if err := h.checkKeyEpochRoom(epoch); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context) error {
		// Serialize with other configuration writers outside writeMu.
		release, err := h.configMu.Lock(ctx)
		if err != nil {
			return err
		}
		defer release()

		// Seal the read key for the next configuration, then publish.
		envelopes, err := h.configEnvelopes(ctx, current, epoch, entry)
		if err != nil {
			return err
		}
		entryData, err := entry.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal config change")
		}
		req := &api.PostConfigStateRequest{
			ConfigChange: entryData, Invites: invites, RecoveryEnvelopes: envelopes,
		}
		if epoch != nil {
			req.KeyEpochPresence = &api.PostConfigStateRequest_KeyEpoch{KeyEpoch: epoch}
		}
		return h.publishConfig(ctx, entry, req)
	}, nil
}

// configCarried returns the key epoch the local grant is read from, and the
// changed key epoch and invites that a write of prev to next carries.
func (h *cloudSOHost) configCarried(prev, next *sobject.SOState) (*sobject.SOKeyEpoch, *sobject.SOKeyEpoch, []*sobject.SOInvite) {
	// Read the current epoch from the verified epochs.
	var epochs []*sobject.SOKeyEpoch
	h.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { epochs = cloneVTSlice(h.keyEpochs) })
	current := currentEpochWithFallback(prev, epochs)

	// Carry only a changed epoch and changed invites.
	var epoch *sobject.SOKeyEpoch
	if nextEpoch := next.CurrentKeyEpoch(); !nextEpoch.EqualVT(prev.CurrentKeyEpoch()) {
		epoch = nextEpoch.CloneVT()
	}
	var invites []*sobject.SOInvite
	if !slices.EqualFunc(prev.GetInvites(), next.GetInvites(), (*sobject.SOInvite).EqualVT) {
		invites = cloneVTSlice(next.GetInvites())
	}
	return current, epoch, invites
}

// configEnvelopes seals the read key of the local grant in current for each
// entity of the config entry makes, at epoch when the change carries one.
func (h *cloudSOHost) configEnvelopes(
	ctx context.Context,
	current, epoch *sobject.SOKeyEpoch,
	entry *sobject.SOConfigChange,
) ([]*sobject.SOEntityRecoveryEnvelope, error) {
	// Recover the read key from the local grant.
	grant := current.FindGrant(h.peerID.String())
	if grant == nil {
		return nil, errors.New("local grant not found")
	}
	grantInner, err := grant.DecryptInnerData(h.privKey, h.soID)
	if err != nil {
		return nil, errors.Wrap(err, "decrypt local grant")
	}

	// Seal it for each entity of the next configuration.
	cfg, err := configWithConfigChangeHash(entry)
	if err != nil {
		return nil, err
	}
	keyEpoch := current.GetEpoch()
	if epoch != nil {
		keyEpoch = epoch.GetEpoch()
	}
	envelopes, err := buildSORecoveryEnvelopes(ctx, h.client, h.soID, cfg, keyEpoch, grantInner)
	if err != nil {
		return nil, errors.Wrap(err, "build recovery envelopes")
	}
	return envelopes, nil
}

// publishConfig queues entry with req and waits for the cloud's decision.
// The caller holds configMu.
func (h *cloudSOHost) publishConfig(ctx context.Context, entry *sobject.SOConfigChange, req *api.PostConfigStateRequest) error {
	revision, err := h.queueConfig(ctx, entry, req)
	if err != nil {
		return err
	}
	return h.awaitConfig(ctx, revision)
}

// queueConfig stores entry as the pending change once no other change is
// undecided, and returns its revision. It returns ErrConfigChainHeadMismatch,
// storing nothing, when the verified head is no longer the entry's base.
// An entry signed on an accepted head the verified chain has not reached,
// as after a cloud snapshot, waits for one chain sync first.
func (h *cloudSOHost) queueConfig(ctx context.Context, entry *sobject.SOConfigChange, req *api.PostConfigStateRequest) ([]byte, error) {
	revision, err := sobject.HashSOConfigChange(entry)
	if err != nil {
		return nil, errors.Wrap(err, "hash config change")
	}
	var synced bool
	for {
		release, err := h.lockAcceptKeepVersion(ctx)
		if err != nil {
			return nil, err
		}

		// Wait for an undecided change loaded on mount.
		held := h.pendingConfig
		if configUndecided(held) {
			if bytes.Equal(held.GetRevision(), revision) {
				release()
				return revision, nil
			}
			var ch <-chan struct{}
			var ended bool
			h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
				ch, ended = getWaitCh(), h.configEnded
			})
			release()
			if ended {
				return nil, errHostClosed
			}
			h.configRoutine.Trigger()
			select {
			case <-ctx.Done():
				return nil, errors.Wrapf(ctx.Err(), "wait for the pending configuration change %x in phase %s", held.GetRevision(), held.GetPhase())
			case <-ch:
			}
			continue
		}

		// A writer that may have left the object queues no further change:
		// it would replace the record that keeps it from writing.
		if h.configDeparts {
			release()
			return nil, errLocalDeparting
		}

		// Compare the base with the verified head, verifying the chain up to
		// an accepted head ahead of it once.
		stateHead := h.stateCtr.GetValue().GetConfig().GetConfigChainHash()
		head := h.lastConfigChainHash
		if len(head) == 0 {
			head = stateHead
		}
		if !bytes.Equal(head, entry.GetPreviousHash()) {
			release()
			if synced || !bytes.Equal(stateHead, entry.GetPreviousHash()) {
				return nil, sobject.ErrConfigChainHeadMismatch
			}
			if err := h.syncConfigChainSingleflight(ctx, stateHead); err != nil {
				return nil, err
			}
			synced = true
			continue
		}
		intent := &api.PendingSOConfigPublication{
			Revision:         revision,
			BaseConfigHash:   bytes.Clone(entry.GetPreviousHash()),
			Request:          req,
			Phase:            api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED,
			PrerequisiteLane: h.laneID,
		}
		err = h.writePendingConfigLocked(ctx, intent)
		h.replaceAcceptVersion()
		if err != nil {
			err = h.persistUnknown(err)
		}
		release()
		if err != nil {
			return nil, err
		}
		h.configRoutine.Trigger()
		return revision, nil
	}
}

// awaitConfig waits for the decision on the pending change revision. Once
// the change is stored, an ended host or context returns
// errConfigOutcomeUnknown, never a plain cancellation.
func (h *cloudSOHost) awaitConfig(ctx context.Context, revision []byte) error {
	for {
		var held *api.PendingSOConfigPublication
		var ended bool
		var ch <-chan struct{}
		h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			held, ended, ch = h.pendingConfig, h.configEnded, getWaitCh()
		})
		if !bytes.Equal(held.GetRevision(), revision) {
			return errConfigOutcomeUnknown
		}
		if !configUndecided(held) {
			return configOutcome(held.GetPhase())
		}
		if ended {
			return errConfigOutcomeUnknown
		}
		select {
		case <-ctx.Done():
			return errConfigOutcomeUnknown
		case <-ch:
		}
	}
}

// publishPendingConfig drives the pending change to a decision. It runs on
// configRoutine for the host's run, and returns once the change is decided,
// the host closed, or its context ended. Every post after the first and
// every failed step waits a bounded, growing delay, so a cloud that keeps
// failing the post is not posted to in a loop.
//
// With the write barrier off it does nothing: an ended host would keep
// settling the change over the next mount's cache. A stored change waits for
// a mount with the barrier.
//
// It shows each step in configStep: sending, waiting for the uploads before
// the change, or retrying since the first of consecutive failed steps.
func (h *cloudSOHost) publishPendingConfig(ctx context.Context) {
	// Leave a stored change to a mount with the write barrier.
	if cloudWriteBarrierOff {
		return
	}

	// Drive the change, showing no step once the routine ends.
	defer h.setConfigStep(nil)
	delay := configRetryMin
	var posted bool
	var failing *sobject.SOConfigChangeRetrying
	for {
		// Stop once the held change is decided.
		held := h.heldConfig()
		if !configUndecided(held) {
			return
		}

		// Show the attempt: retrying while earlier steps failed.
		step := &sobject.SOConfigChangeState{ChangeType: configChangeType(held)}
		if failing != nil {
			step.State = &sobject.SOConfigChangeState_Retrying{Retrying: failing}
		} else {
			step.State = &sobject.SOConfigChangeState_Sending{Sending: &sobject.SOConfigChangeSending{}}
		}
		h.setConfigStep(step)

		// Post a queued change, or settle a reconciling one.
		var err error
		if held.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_QUEUED {
			if posted && !h.waitConfigRetry(ctx, &delay) {
				return
			}
			posted = true
			err = h.postPendingConfig(ctx, held, step)
		} else {
			err = h.reconcilePendingConfig(ctx, held)
		}

		// End with the run, or retry the failed step after a wait.
		if ctx.Err() != nil || errors.Is(err, errHostClosed) || errors.Is(err, errConfigUnapplied) || errors.Is(err, sobject.ErrStateWriteUnknown) {
			return
		}
		if err == nil {
			failing = nil
			continue
		}
		if !errors.Is(err, errConfigUnsettled) {
			h.le.WithError(err).Warn("configuration change publication step failed")
		}
		since := failing.GetFailingSince()
		if since == nil {
			since = timestamppb.Now()
		}
		failing = &sobject.SOConfigChangeRetrying{Error: err.Error(), FailingSince: since}
		h.setConfigStep(&sobject.SOConfigChangeState{
			ChangeType: step.GetChangeType(),
			State:      &sobject.SOConfigChangeState_Retrying{Retrying: failing},
		})
		if !h.waitConfigRetry(ctx, &delay) {
			return
		}
	}
}

// configChangeType returns the type of the change p carries, or UNKNOWN when
// its request does not decode.
func configChangeType(p *api.PendingSOConfigPublication) sobject.SOConfigChangeType {
	entry := &sobject.SOConfigChange{}
	if err := entry.UnmarshalVT(p.GetRequest().GetConfigChange()); err != nil {
		return sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_UNKNOWN
	}
	return entry.GetChangeType()
}

// setConfigStep shows step as configRoutine's step, waking watchers only when
// it changed.
func (h *cloudSOHost) setConfigStep(step *sobject.SOConfigChangeState) {
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !h.configStep.EqualVT(step) {
			h.configStep = step
			broadcast()
		}
	})
}

// configChangeState returns where the undecided configuration change stands,
// nil while none is driven, and a channel closed when it may have changed.
// Every configuration writer on this host waits while it is set.
func (h *cloudSOHost) configChangeState() (*sobject.SOConfigChangeState, <-chan struct{}) {
	var step *sobject.SOConfigChangeState
	var ch <-chan struct{}
	h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		step, ch = h.configStep, getWaitCh()
	})
	return step, ch
}

// retryConfigNow ends configRoutine's wait after a failed step, so the step
// runs again at once. It does nothing unless the change is retrying.
func (h *cloudSOHost) retryConfigNow() {
	h.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if h.configStep.GetRetrying() != nil {
			h.configRetryNow = true
			broadcast()
		}
	})
}

// waitConfigRetry waits delay, then doubles it up to configRetryMax. A
// retryConfigNow ends the wait early and resets the delay. It reports false
// when ctx ends first.
func (h *cloudSOHost) waitConfigRetry(ctx context.Context, delay *time.Duration) bool {
	timer := time.NewTimer(*delay)
	defer timer.Stop()
	*delay = min(2**delay, configRetryMax)
	for {
		// Take a retry request, or the channel that wakes on the next one.
		var retry bool
		var ch <-chan struct{}
		h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			retry, h.configRetryNow, ch = h.configRetryNow, false, getWaitCh()
		})
		if retry {
			*delay = configRetryMin
			return true
		}

		// Wait for the delay, a host broadcast, or the end of ctx.
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		//gostyle:timer bounded retry of a failed lane step
		case <-timer.C:
			return true
		}
	}
}

// postPendingConfig posts the queued change held once its prerequisites are
// in the cloud, and records what the reply decides. It returns nil only after
// moving the change to another phase.
func (h *cloudSOHost) postPendingConfig(ctx context.Context, held *api.PendingSOConfigPublication, step *sobject.SOConfigChangeState) error {
	// Post the retained request once the work before it is in the cloud.
	if err := h.awaitConfigPrerequisite(ctx, held, step); err != nil {
		return err
	}
	req := held.GetRequest()
	revision := held.GetRevision()
	err := h.client.PostConfigStateRequest(ctx, h.soID, req)
	refusal := configRefusal(err)

	// Record what the reply decides.
	switch {
	case err == nil:
		entry := &sobject.SOConfigChange{}
		if err := entry.UnmarshalVT(req.GetConfigChange()); err != nil {
			return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_REJECTED)
		}
		var invites []*sobject.SOInvite
		if len(req.GetInvites()) != 0 || isInviteChange(entry.GetChangeType()) {
			invites = cloneVTSlice(req.GetInvites())
			if invites == nil {
				invites = []*sobject.SOInvite{}
			}
		}
		err := h.acceptConfigMutation(ctx, entry, invites, req.GetKeyEpoch().CloneVT(), true)
		if err == nil || errors.Is(err, errConfigUnapplied) || errors.Is(err, sobject.ErrStateWriteUnknown) {
			return err
		}
		// The cloud holds the change but the held state refused it: the
		// verified chain decides.
		h.le.WithError(err).Warn("accepted configuration change did not apply, reconciling")
		return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING)
	case refusal != api.PendingSOConfigPhase_PendingSOConfigPhase_UNKNOWN:
		return h.settleRefusedConfig(ctx, held, refusal)
	case ctx.Err() != nil:
		return ctx.Err()
	default:
		// A conflict, a server failure or a lost reply: the post may
		// have committed.
		return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_RECONCILING)
	}
}

// configRefusal returns the phase a refusal of a config-state post decides
// for a change never sent before, or UNKNOWN when a later post may succeed.
func configRefusal(err error) api.PendingSOConfigPhase {
	switch {
	case clouderror.IsWriteGated(err):
		return api.PendingSOConfigPhase_PendingSOConfigPhase_GATED
	case IsCloudErrorStatus(err, 403):
		return api.PendingSOConfigPhase_PendingSOConfigPhase_REVOKED
	case configRequestInvalid(err):
		return api.PendingSOConfigPhase_PendingSOConfigPhase_REJECTED
	default:
		return api.PendingSOConfigPhase_PendingSOConfigPhase_UNKNOWN
	}
}

// settleRefusedConfig settles held, whose post the cloud refused with the
// phase refusal. A change never sent committed nothing, so the refusal
// decides it. A sent change is decided by the verified chain: accepted when
// the chain holds it, a conflict when it holds a rival of its base, and the
// refusal only when it holds neither. It returns nil only after moving the
// change to another phase.
func (h *cloudSOHost) settleRefusedConfig(ctx context.Context, held *api.PendingSOConfigPublication, refusal api.PendingSOConfigPhase) error {
	// Settle a change never sent by its refusal.
	revision := held.GetRevision()
	if !held.GetSent() {
		return h.settlePendingConfig(ctx, revision, refusal)
	}

	// Read the chain. A peer that can no longer read it cannot learn the
	// outcome.
	resp, head, err := h.fetchConfigChain(ctx)
	if IsCloudErrorStatus(err, 403) || IsCloudErrorStatus(err, 404) {
		return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_OUTCOME_UNKNOWN)
	}
	if err != nil {
		return err
	}

	// Settle by the refusal when the chain decides nothing.
	settled, err := settleConfigFromChain(held, resp.GetConfigChanges())
	if err != nil {
		return err
	}
	if settled == held {
		return h.settlePendingConfig(ctx, revision, refusal)
	}

	// Verify and accept the chain, which settles the change in the same
	// write.
	if err := h.syncConfigChainResponse(ctx, resp, head); err != nil && !errors.Is(err, sobject.ErrNotParticipant) {
		return err
	}
	if h.heldConfig() == held {
		return errConfigUnsettled
	}
	return nil
}

// configRequestInvalid reports whether err is a cloud refusal of the request
// itself, which a repost cannot change: a 4xx other than a conflict, an
// authorization failure, a timeout or rate limiting.
func configRequestInvalid(err error) bool {
	var ce *cloudError
	if !errors.As(err, &ce) || ce.StatusCode < 400 || ce.StatusCode >= 500 {
		return false
	}
	switch ce.StatusCode {
	case 401, 403, 408, 409, 429:
		return false
	default:
		return true
	}
}

// isInviteChange reports whether a change of type t replaces the invites.
func isInviteChange(t sobject.SOConfigChangeType) bool {
	switch t {
	case sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES:
		return true
	default:
		return false
	}
}

// awaitConfigPrerequisite waits until the cloud holds the local work accepted
// before held. On publication lanes that is every obligation at or below its
// prerequisite lane, which the lanes post on their own. On the whole-queue
// path it flushes the queue, outside every host lock. While it waits it
// shows the uploads step, and step again once it returns.
func (h *cloudSOHost) awaitConfigPrerequisite(ctx context.Context, held *api.PendingSOConfigPublication, step *sobject.SOConfigChangeState) error {
	if h.syncer == nil {
		return nil
	}
	defer h.setConfigStep(step)
	uploads := &sobject.SOConfigChangeState{
		ChangeType: step.GetChangeType(),
		State:      &sobject.SOConfigChangeState_Uploads{Uploads: &sobject.SOConfigChangeUploads{}},
	}
	for {
		var pending *api.PendingSOPublication
		var ch <-chan struct{}
		h.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			pending, ch = h.pending, getWaitCh()
		})
		switch {
		case pending == nil:
			return nil
		case pending.GetLanes().SizeVT() == 0:
			h.setConfigStep(uploads)
			return h.syncer.FlushNow(ctx)
		case !laneWorkAtOrBelow(pending.GetLanes(), held.GetPrerequisiteLane()):
			return nil
		}
		h.setConfigStep(uploads)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// laneWorkAtOrBelow reports whether lanes hold an obligation with an identity
// at or below id.
func laneWorkAtOrBelow(lanes *api.PublicationLanes, id uint64) bool {
	if cp := lanes.GetCheckpoint(); cp.SizeVT() != 0 && cp.GetId() <= id {
		return true
	}
	return slices.ContainsFunc(lanes.GetBatches(), func(b *api.PublicationBatch) bool {
		return b.GetId() <= id
	})
}

// reconcilePendingConfig settles the reconciling change held from the
// retained history or the verified config chain. It returns nil only after
// moving the change to another phase.
func (h *cloudSOHost) reconcilePendingConfig(ctx context.Context, held *api.PendingSOConfigPublication) error {
	// A peer import or an earlier verify may already hold the change.
	revision := held.GetRevision()
	retained, err := h.readConfigEntry(ctx, h.soID, revision)
	if err != nil {
		return err
	}
	if retained != nil {
		return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED)
	}

	// Read the chain. A peer that can no longer read it cannot learn the
	// outcome, and never posts the change again.
	resp, head, err := h.fetchConfigChain(ctx)
	if IsCloudErrorStatus(err, 403) || IsCloudErrorStatus(err, 404) {
		return h.settlePendingConfig(ctx, revision, api.PendingSOConfigPhase_PendingSOConfigPhase_OUTCOME_UNKNOWN)
	}
	if err != nil {
		return err
	}

	// Verify and accept the chain, which settles the change in the same
	// write.
	if err := h.syncConfigChainResponse(ctx, resp, head); err != nil && !errors.Is(err, sobject.ErrNotParticipant) {
		return err
	}
	after := h.heldConfig()
	if after == held {
		return errConfigUnsettled
	}
	if after.GetPhase() == api.PendingSOConfigPhase_PendingSOConfigPhase_ACCEPTED {
		h.triggerPull()
	}
	return nil
}

// fetchConfigChain reads the cloud's config chain and the hash of its head.
// An empty chain returns errConfigUnsettled.
// A failed read returns the client's error unwrapped.
func (h *cloudSOHost) fetchConfigChain(ctx context.Context) (*sobject.SOConfigChainResponse, []byte, error) {
	// Read and decode the chain.
	data, err := h.client.GetConfigChain(ctx, h.soID)
	if err != nil {
		return nil, nil, err
	}
	resp := &sobject.SOConfigChainResponse{}
	if err := resp.UnmarshalVT(data); err != nil {
		return nil, nil, errors.Wrap(err, "parse config chain response")
	}

	// Hash its head.
	entries := resp.GetConfigChanges()
	if len(entries) == 0 {
		return nil, nil, errConfigUnsettled
	}
	head, err := sobject.HashSOConfigChange(entries[len(entries)-1])
	if err != nil {
		return nil, nil, errors.Wrap(err, "hash config chain head")
	}
	return resp, head, nil
}

// acceptConfigFromChain verifies and accepts the cloud's config chain when it
// holds entry. It returns errConfigUnsettled when the chain lacks entry.
func (h *cloudSOHost) acceptConfigFromChain(ctx context.Context, entry *sobject.SOConfigChange) error {
	// Read the chain and find the change in it.
	revision, err := sobject.HashSOConfigChange(entry)
	if err != nil {
		return errors.Wrap(err, "hash config change")
	}
	resp, head, err := h.fetchConfigChain(ctx)
	if err != nil {
		return err
	}
	held, err := configChainHolds(resp.GetConfigChanges(), revision)
	if err != nil || !held {
		return cmp.Or(err, errConfigUnsettled)
	}

	// Verify and accept it. A change that removed the local peer is still
	// accepted.
	if err := h.syncConfigChainResponse(ctx, resp, head); err != nil && !errors.Is(err, sobject.ErrNotParticipant) {
		return err
	}
	return nil
}

// configChainHolds reports whether entries hold the change hashed revision.
func configChainHolds(entries []*sobject.SOConfigChange, revision []byte) (bool, error) {
	for _, entry := range entries {
		hash, err := sobject.HashSOConfigChange(entry)
		if err != nil {
			return false, errors.Wrap(err, "hash config chain entry")
		}
		if bytes.Equal(hash, revision) {
			return true, nil
		}
	}
	return false, nil
}
