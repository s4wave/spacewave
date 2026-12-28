package resource_session

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	provider_transfer "github.com/s4wave/spacewave/core/provider/transfer"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	"github.com/sirupsen/logrus"
)

// transferManager tracks an active transfer operation on a session resource.
type transferManager struct {
	mtx      sync.Mutex
	transfer *provider_transfer.Transfer
	rc       *routine.RoutineContainer
	// running is set from the claim of a StartTransfer until its run stops.
	running bool
	// start is the StartTransfer that claimed the manager and has not
	// published its run, or nil.
	start *transferStart
	// finish releases rc's source fence and clears running once rc's routine
	// has exited. Idempotent.
	finish func()
}

// transferStart is a StartTransfer that is preparing its run.
type transferStart struct {
	// cancel ends the start. A start canceled under the manager lock never
	// publishes its run.
	cancel context.CancelFunc
	// done closes when a start that published nothing gave the claim back.
	done chan struct{}
}

// stopTransfer stops the transfer routine rc and runs finish once the
// routine has exited, which may outlast the call: a routine stopped this way
// runs no exit callback. The returned channel closes after finish.
func stopTransfer(rc *routine.RoutineContainer, finish func()) <-chan struct{} {
	done := make(chan struct{})
	exited, _ := rc.SetRoutine(nil)
	go func() {
		if exited != nil {
			<-exited
		}
		finish()
		close(done)
	}()
	return done
}

// GetActiveTransfer returns the currently active transfer, or nil if none.
func (r *SessionResource) GetActiveTransfer() *provider_transfer.Transfer {
	r.transferMgr.mtx.Lock()
	defer r.transferMgr.mtx.Unlock()
	return r.transferMgr.transfer
}

// GetTransferInventory returns the list of spaces on a session for transfer planning.
func (r *SessionResource) GetTransferInventory(
	ctx context.Context,
	req *s4wave_session.GetTransferInventoryRequest,
) (*s4wave_session.GetTransferInventoryResponse, error) {
	// Require a session index.
	sessionIdx := req.GetSessionIndex()
	if sessionIdx == 0 {
		return nil, errors.New("session_index is required")
	}

	// Look up the target session by index.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, r.b, "", false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "lookup session controller")
	}
	defer sessionCtrlRef.Release()

	// Load the session entry for that index.
	sessInfo, err := sessionCtrl.GetSessionByIdx(ctx, sessionIdx)
	if err != nil {
		return nil, errors.Wrap(err, "get session by index")
	}
	if sessInfo == nil {
		return nil, session.ErrSessionNotFound
	}

	// Access the provider account for that session.
	provRef := sessInfo.GetSessionRef().GetProviderResourceRef()
	provAcc, provAccRef, err := provider.ExAccessProviderAccount(
		ctx, r.b,
		provRef.GetProviderId(),
		provRef.GetProviderAccountId(),
		false, nil,
	)
	if err != nil {
		return nil, errors.Wrap(err, "access provider account")
	}
	defer provAccRef.Release()

	// Get the shared object list.
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object feature")
	}

	// Watch the account's SharedObject list.
	soListWatchable, relSoList, err := soFeature.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, errors.Wrap(err, "access shared object list")
	}
	defer relSoList()

	// Wait for a SharedObject list the provider confirmed.
	soList, err := sobject.WaitConfirmedSharedObjectList(ctx, soListWatchable)
	if err != nil {
		return nil, errors.Wrap(err, "wait for shared object list")
	}

	// Filter to spaces.
	spaces, err := space.FilterSharedObjectList(soList.GetSharedObjects(), func(_ *sobject.SharedObjectListEntry, _ error) error {
		return nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "filter shared object list")
	}

	// The well-known CDN Space is not a transferable resource.
	spaces = filterOutCdnSpace(spaces)

	return &s4wave_session.GetTransferInventoryResponse{Spaces: spaces}, nil
}

// StartTransfer starts a transfer operation between two sessions. CancelTransfer
// ends it with context.Canceled before the transfer runs.
func (r *SessionResource) StartTransfer(
	ctx context.Context,
	req *s4wave_session.StartTransferRequest,
) (*s4wave_session.StartTransferResponse, error) {
	// Require a transfer mode and two different session indexes.
	mode := req.GetMode()
	if mode == provider_transfer.TransferMode_TransferMode_UNKNOWN {
		return nil, errors.New("transfer mode is required")
	}
	srcIdx := req.GetSourceSessionIndex()
	tgtIdx := req.GetTargetSessionIndex()
	if srcIdx == 0 || tgtIdx == 0 {
		return nil, errors.New("source and target session indexes are required")
	}
	if srcIdx == tgtIdx {
		return nil, errors.New("source and target sessions must be different")
	}

	// Let CancelTransfer end the preparation without ending the call.
	callCtx := ctx
	ctx, startCancel := context.WithCancel(ctx)
	defer startCancel()
	start := &transferStart{cancel: startCancel, done: make(chan struct{})}

	// Claim the transfer slot, so a concurrent start is refused. The previous
	// routine is dropped from the manager, so its late finish cannot clear
	// the claim.
	r.transferMgr.mtx.Lock()
	if r.transferMgr.running {
		r.transferMgr.mtx.Unlock()
		return nil, errors.New("a transfer is already in progress")
	}
	r.transferMgr.running = true
	r.transferMgr.start = start
	r.transferMgr.rc, r.transferMgr.finish = nil, nil
	r.transferMgr.mtx.Unlock()

	// Give the slot back if the start returns before its routine runs.
	started := false
	defer func() {
		if !started {
			r.transferMgr.mtx.Lock()
			r.transferMgr.running = false
			r.transferMgr.start = nil
			r.transferMgr.mtx.Unlock()
			close(start.done)
		}
	}()

	// Look up the session controller.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, r.b, "", false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "lookup session controller")
	}
	defer sessionCtrlRef.Release()

	// Look up the source and target sessions.
	srcEntry, err := sessionCtrl.GetSessionByIdx(ctx, srcIdx)
	if err != nil {
		return nil, errors.Wrap(err, "get source session")
	}
	if srcEntry == nil {
		return nil, errors.New("source session not found")
	}
	tgtEntry, err := sessionCtrl.GetSessionByIdx(ctx, tgtIdx)
	if err != nil {
		return nil, errors.Wrap(err, "get target session")
	}
	if tgtEntry == nil {
		return nil, errors.New("target session not found")
	}

	// Require complete source and target session identities so checkpoints
	// always record immutable provider, account, and session IDs.
	srcProv := srcEntry.GetSessionRef().GetProviderResourceRef()
	tgtProv := tgtEntry.GetSessionRef().GetProviderResourceRef()
	if !hasSessionIdentity(srcProv) || !hasSessionIdentity(tgtProv) {
		return nil, errors.New("source and target sessions must have complete identities")
	}

	// Refuse two sessions of one account: the account is both ends, so a
	// Merge or Migrate would delete the target with the source.
	if sameProviderAccount(srcProv, tgtProv) {
		return nil, errors.New("source and target sessions belong to the same account")
	}

	// Build the checkpoint store on the source account and refuse to resume an
	// interrupted run whose indexes no longer name its recorded sessions. Check
	// before fencing, copying, or deleting anything.
	checkpoint, err := buildCheckpointStore(ctx, r.b, srcEntry)
	if err != nil {
		return nil, errors.Wrap(err, "build checkpoint store")
	}
	if err := checkResume(ctx, checkpoint, srcIdx, tgtIdx, srcProv, tgtProv); err != nil {
		return nil, err
	}

	// Also check checkpoints on the target and calling accounts in case the
	// source index was swapped or reassigned to another account since the
	// interrupted run saved its checkpoint on the original source volume.
	tgtCheckpoint, err := buildCheckpointStore(ctx, r.b, tgtEntry)
	if err != nil {
		return nil, errors.Wrap(err, "build target checkpoint store")
	}
	if err := checkResume(ctx, tgtCheckpoint, srcIdx, tgtIdx, srcProv, tgtProv); err != nil {
		return nil, err
	}
	if callerCheckpoint := buildCallerCheckpointStore(r, srcProv, tgtProv); callerCheckpoint != nil {
		if err := checkResume(ctx, callerCheckpoint, srcIdx, tgtIdx, srcProv, tgtProv); err != nil {
			return nil, err
		}
	}

	// Build source and target transfer adapters.
	source, cleanup, err := buildTransferSource(ctx, r.b, srcEntry)
	if err != nil {
		return nil, errors.Wrap(err, "build transfer source")
	}

	// Fence creates and joins on a source the run deletes, until the run
	// exits, so the run's Space list is complete. A cloud source needs no
	// fence: its creates are server RPCs, and its delete keeps the cloud
	// account's Spaces.
	releaseFence := func() {}
	if fencer, ok := cleanup.(provider_transfer.FencedSource); ok && (mode == provider_transfer.TransferMode_TransferMode_MERGE ||
		mode == provider_transfer.TransferMode_TransferMode_MIGRATE) {
		releaseFence, err = fencer.FenceSharedObjects(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "fence source shared objects")
		}
	}
	defer func() {
		if !started {
			releaseFence()
		}
	}()
	target, err := buildTransferTarget(ctx, r.b, tgtEntry)
	if err != nil {
		return nil, errors.Wrap(err, "build transfer target")
	}

	// Log the transfer with its source and target sessions.
	le := r.le.WithFields(logrus.Fields{
		"transfer-src":  srcIdx,
		"transfer-tgt":  tgtIdx,
		"transfer-mode": mode.String(),
	})

	// Sign the transferred Spaces as the peer the target holds after the transfer.
	owner, err := transferOwnerKey(ctx, mode, source, target)
	if err != nil {
		return nil, errors.Wrap(err, "load transfer owner key")
	}

	// Migrate gives the target the source's identity before deleting the source.
	var copyIdentity func(context.Context) error
	if mode == provider_transfer.TransferMode_TransferMode_MIGRATE {
		srcVol, tgtVol := getTransferSourceVolume(source), getTransferTargetVolume(target)
		if srcVol == nil || tgtVol == nil {
			return nil, errors.New("migrate needs source and target volumes")
		}
		if rekeyer, ok := target.(interface {
			TransferKeypair(context.Context, volume.Volume) error
		}); ok {
			copyIdentity = func(ctx context.Context) error {
				return rekeyer.TransferKeypair(ctx, srcVol)
			}
		} else {
			copyIdentity = func(ctx context.Context) error {
				return provider_transfer.TransferKeypair(ctx, srcVol, tgtVol)
			}
		}
	}

	// Merge and Migrate delete the source account once every Space moved, its
	// sessions before its volume.
	store, ok := source.(provider.AccountSessionStoreProvider)
	if !ok {
		return nil, errors.New("transfer source exposes no session store")
	}
	deleteSource := func(ctx context.Context) error {
		sessCtrl, sessCtrlRef, err := session.ExLookupSessionController(ctx, r.b, "", false, nil)
		if err != nil {
			return errors.Wrap(err, "lookup session controller")
		}
		defer sessCtrlRef.Release()
		return deleteProviderAccount(
			ctx, le, r.b, sessCtrl,
			srcProv.GetProviderId(), srcProv.GetProviderAccountId(),
			store.AccountSessionObjectStoreID(), store.GetVolume(),
		)
	}

	// Build the transfer from the source, target, and checkpoint store.
	xfer := provider_transfer.NewTransfer(
		le,
		mode,
		source,
		target,
		owner,
		srcIdx,
		tgtIdx,
		&provider_transfer.TransferOptions{
			Cleanup:        cleanup,
			DeleteSource:   deleteSource,
			Checkpoint:     checkpoint,
			SourceSession:  srcProv,
			TargetSession:  tgtProv,
			FilterSpaceIDs: req.GetSpaceIds(),
			CopyIdentity:   copyIdentity,
		},
	)

	// Run the transfer on a routine owned by this resource.
	// finish releases the fence and marks the transfer stopped once the
	// routine has exited.
	var rc *routine.RoutineContainer
	finished := make(chan struct{})
	finish := sync.OnceFunc(func() {
		// Release the fence and free the slot if this run still holds it.
		defer close(finished)
		releaseFence()
		r.transferMgr.mtx.Lock()
		if r.transferMgr.rc == rc {
			r.transferMgr.running = false
		}
		r.transferMgr.mtx.Unlock()
	})

	// Build the routine that executes the transfer.
	rc = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "transfer"),
		routine.WithExitCb(func(_ error) { finish() }),
	)
	rc.SetRoutine(func(ctx context.Context) error {
		// Execute the transfer; a failure is in its state.
		return xfer.Execute(ctx)
	})

	// Publish the running transfer, unless CancelTransfer ended this start.
	r.transferMgr.mtx.Lock()
	if err := ctx.Err(); err != nil {
		r.transferMgr.mtx.Unlock()
		return nil, err
	}
	r.transferMgr.transfer = xfer
	r.transferMgr.rc = rc
	r.transferMgr.finish = finish
	r.transferMgr.start = nil
	r.transferMgr.mtx.Unlock()

	// Start the routine, which now owns the fence, and wait for it to leave
	// IDLE. A cancel can stop the routine before it does.
	started = true
	rc.SetContext(r.ctx, false)
	for {
		state, ch := xfer.WatchState()
		if state.GetPhase() != provider_transfer.TransferPhase_TransferPhase_IDLE {
			break
		}
		select {
		case <-callCtx.Done():
			stopTransfer(rc, finish)
			return nil, callCtx.Err()
		case <-finished:
			if xfer.GetState().GetPhase() == provider_transfer.TransferPhase_TransferPhase_IDLE {
				return nil, context.Canceled
			}
		case <-ch:
		}
	}

	return &s4wave_session.StartTransferResponse{}, nil
}

// WatchTransferProgress streams transfer state updates for an active transfer.
func (r *SessionResource) WatchTransferProgress(
	req *s4wave_session.WatchTransferProgressRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchTransferProgressStream,
) error {
	// Use the stream context for the progress watch.
	ctx := strm.Context()

	// Read the active transfer under the manager lock.
	r.transferMgr.mtx.Lock()
	xfer := r.transferMgr.transfer
	r.transferMgr.mtx.Unlock()

	// Report that no transfer is active.
	if xfer == nil {
		return errors.New("no transfer in progress")
	}

	// Send progress whenever the transfer state changes.
	var prev *provider_transfer.TransferState
	for {
		state, ch := xfer.WatchState()

		if prev == nil || !state.EqualVT(prev) {
			if err := strm.Send(&s4wave_session.WatchTransferProgressResponse{
				State: state,
			}); err != nil {
				return err
			}
			prev = state
		}

		// If the transfer has ended, send the final state and return.
		phase := state.GetPhase()
		if phase == provider_transfer.TransferPhase_TransferPhase_COMPLETE ||
			phase == provider_transfer.TransferPhase_TransferPhase_NOT_MOVED ||
			phase == provider_transfer.TransferPhase_TransferPhase_FAILED {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// CancelTransfer stops the transfer that is starting or running, and returns
// once it has stopped. It succeeds when there is none, such as one that ended
// before the call arrived.
func (r *SessionResource) CancelTransfer(
	ctx context.Context,
	req *s4wave_session.CancelTransferRequest,
) (*s4wave_session.CancelTransferResponse, error) {
	// End a transfer that is starting under the manager lock, so it cannot
	// publish its run afterward. Otherwise read the running routine.
	r.transferMgr.mtx.Lock()
	rc, finish := r.transferMgr.rc, r.transferMgr.finish
	start, running := r.transferMgr.start, r.transferMgr.running
	if start != nil {
		start.cancel()
	}
	r.transferMgr.mtx.Unlock()
	if !running {
		return &s4wave_session.CancelTransferResponse{}, nil
	}

	// Stop the routine, then release its fence and clear it if it is still
	// current, even when the caller stops waiting.
	var stopped <-chan struct{}
	if start != nil {
		stopped = start.done
	} else {
		stopped = stopTransfer(rc, finish)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	return &s4wave_session.CancelTransferResponse{}, nil
}

// GetTransferStatus returns whether a transfer is active or a checkpoint exists.
func (r *SessionResource) GetTransferStatus(
	ctx context.Context,
	req *s4wave_session.GetTransferStatusRequest,
) (*s4wave_session.GetTransferStatusResponse, error) {
	// Check for an active in-memory transfer.
	r.transferMgr.mtx.Lock()
	xfer := r.transferMgr.transfer
	r.transferMgr.mtx.Unlock()

	// Return the active transfer when one is in memory. A run that finished
	// left no checkpoint, and a Merge or Migrate deleted the volume it lived
	// on, so return without reading it.
	if xfer != nil {
		state := xfer.GetState()
		phase := state.GetPhase()
		if phase == provider_transfer.TransferPhase_TransferPhase_COMPLETE ||
			phase == provider_transfer.TransferPhase_TransferPhase_NOT_MOVED {
			return &s4wave_session.GetTransferStatusResponse{}, nil
		}
		if phase != provider_transfer.TransferPhase_TransferPhase_FAILED {
			return &s4wave_session.GetTransferStatusResponse{
				Active: true,
				State:  state,
			}, nil
		}
	}

	// Check for a checkpoint from an interrupted transfer on the current session.
	cpAcc, ok := r.session.GetProviderAccount().(transferCheckpointAccount)
	if !ok || cpAcc.GetVolume() == nil {
		return &s4wave_session.GetTransferStatusResponse{}, nil
	}

	// Open the checkpoint store for this account.
	objStoreID := cpAcc.TransferCheckpointObjectStoreID()
	volID := cpAcc.GetVolume().GetID()
	cpStore := provider_transfer.NewObjectStoreCheckpointLazy(r.b, objStoreID, volID)

	// Return no checkpoint when none is stored. Report a failed read, because an
	// empty answer would tell the caller that no transfer was interrupted.
	cp, err := cpStore.LoadCheckpoint(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "read transfer checkpoint")
	}
	if cp == nil {
		return &s4wave_session.GetTransferStatusResponse{}, nil
	}

	return &s4wave_session.GetTransferStatusResponse{
		HasCheckpoint: true,
		State:         cp.GetState(),
	}, nil
}

// buildTransferSource creates a TransferSource and optional CleanupSource from a session entry.
func buildTransferSource(
	ctx context.Context,
	b bus.Bus,
	entry *session.SessionListEntry,
) (provider_transfer.TransferSource, provider_transfer.CleanupSource, error) {
	// Read the source session's provider and account IDs.
	provRef := entry.GetSessionRef().GetProviderResourceRef()
	provID := provRef.GetProviderId()
	accountID := provRef.GetProviderAccountId()

	// Open that provider account.
	provAcc, provAccRef, err := provider.ExAccessProviderAccount(ctx, b, provID, accountID, false, nil)
	if err != nil {
		return nil, nil, err
	}
	defer provAccRef.Release()

	// Build a transfer source for the account type.
	switch acc := provAcc.(type) {
	case *provider_local.ProviderAccount:
		src := provider_transfer.NewLocalTransferSource(acc, b)
		return src, src, nil
	case *provider_spacewave.ProviderAccount:
		src := provider_transfer.NewSpacewaveTransferSource(acc, provID, accountID, b)
		return src, src, nil
	default:
		return nil, nil, errors.New("unsupported provider type for transfer source")
	}
}

// buildTransferTarget creates a TransferTarget from a session entry.
func buildTransferTarget(
	ctx context.Context,
	b bus.Bus,
	entry *session.SessionListEntry,
) (provider_transfer.TransferTarget, error) {
	// Read the target session's provider and account IDs.
	provRef := entry.GetSessionRef().GetProviderResourceRef()
	provID := provRef.GetProviderId()
	accountID := provRef.GetProviderAccountId()

	// Open that provider account.
	provAcc, provAccRef, err := provider.ExAccessProviderAccount(ctx, b, provID, accountID, false, nil)
	if err != nil {
		return nil, err
	}
	defer provAccRef.Release()

	// Build a transfer target for the account type.
	switch acc := provAcc.(type) {
	case *provider_local.ProviderAccount:
		return provider_transfer.NewLocalTransferTarget(acc, provID, accountID, b), nil
	case *provider_spacewave.ProviderAccount:
		// Cloud targets require a write-eligible subscription for block store writes.
		subStatus, err := acc.GetSubscriptionStatus(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "check target subscription status")
		}
		if !s4wave_provider_spacewave.BillingStatusFromString(subStatus).IsWriteAllowed() {
			return nil, errors.Errorf("target cloud account subscription is %q: an active subscription is required to transfer data", subStatus)
		}
		return provider_transfer.NewSpacewaveTransferTarget(acc, provID, accountID, b), nil
	default:
		return nil, errors.New("unsupported provider type for transfer target")
	}
}

// transferCheckpointAccount exposes the account volume and object store ID
// for durable transfer checkpoints across local and cloud accounts.
type transferCheckpointAccount interface {
	// GetVolume returns the account volume that holds the checkpoint.
	GetVolume() volume.Volume
	// TransferCheckpointObjectStoreID returns the checkpoint object store ID.
	TransferCheckpointObjectStoreID() string
}

// hasSessionIdentity reports whether ref carries non-empty provider, account,
// and session identifiers.
func hasSessionIdentity(ref *provider.ProviderResourceRef) bool {
	return ref != nil &&
		ref.GetId() != "" &&
		ref.GetProviderId() != "" &&
		ref.GetProviderAccountId() != ""
}

// sameProviderAccount reports whether two session refs name the same provider
// account.
func sameProviderAccount(a, b *provider.ProviderResourceRef) bool {
	return a.GetProviderId() == b.GetProviderId() &&
		a.GetProviderAccountId() == b.GetProviderAccountId()
}

// checkResume refuses a start that resumes an interrupted run recorded in
// checkpoint when either session index no longer names the session the run
// started with, or when a legacy checkpoint lacks recorded session identities.
//
// Invariants (data-deletion guard):
//   - Session indexes are reused after account deletion, so matching indexes
//     alone never proves the source and target are the same accounts.
//   - Resume is allowed only when the checkpoint records complete source and
//     target session identities and both exactly match srcProv and tgtProv.
//   - Any mismatch or missing identity fails closed before copying or deleting
//     anything, and drops the stale checkpoint so the user can start a fresh
//     transfer explicitly.
func checkResume(
	ctx context.Context,
	checkpoint provider_transfer.CheckpointStore,
	srcIdx, tgtIdx uint32,
	srcProv, tgtProv *provider.ProviderResourceRef,
) error {
	// Skip when no checkpoint store is available.
	if checkpoint == nil {
		return nil
	}

	// Load the interrupted run, if any.
	cp, err := checkpoint.LoadCheckpoint(ctx)
	if err != nil {
		return errors.Wrap(err, "load transfer checkpoint")
	}
	if cp == nil {
		return nil
	}

	// A start with different session indexes is a new run, not a resume of
	// this checkpoint.
	if cp.GetState().GetSourceSessionIndex() != srcIdx || cp.GetState().GetTargetSessionIndex() != tgtIdx {
		return nil
	}

	// Resume only when both recorded session identities are present and still
	// match the sessions at srcIdx and tgtIdx. Legacy checkpoints without
	// recorded identities fail closed.
	if hasSessionIdentity(cp.GetSourceSession()) &&
		hasSessionIdentity(cp.GetTargetSession()) &&
		cp.GetSourceSession().EqualVT(srcProv) &&
		cp.GetTargetSession().EqualVT(tgtProv) {
		return nil
	}

	// Drop the stale or unverified checkpoint before refusing so the user is
	// not blocked behind an unresumable run and can start a new transfer.
	if err := checkpoint.DeleteCheckpoint(ctx); err != nil {
		return errors.Wrap(err, "drop stale transfer checkpoint")
	}
	if !hasSessionIdentity(cp.GetSourceSession()) || !hasSessionIdentity(cp.GetTargetSession()) {
		return errors.New("the interrupted transfer checkpoint lacks session identities; start a new transfer")
	}
	return errors.New("the interrupted transfer's sessions changed since it started; start a new transfer")
}

// buildCallerCheckpointStore returns a checkpoint store for the calling
// session's account when that account differs from both srcProv and tgtProv.
func buildCallerCheckpointStore(
	r *SessionResource,
	srcProv, tgtProv *provider.ProviderResourceRef,
) provider_transfer.CheckpointStore {
	// Skip when the calling session has no mounted checkpoint account or
	// already matches the source or target account.
	if r.session == nil {
		return nil
	}
	callerProv := r.session.GetSessionRef().GetProviderResourceRef()
	if sameProviderAccount(callerProv, srcProv) || sameProviderAccount(callerProv, tgtProv) {
		return nil
	}

	// Build a checkpoint store when the calling account exposes a volume.
	cpAcc, ok := r.session.GetProviderAccount().(transferCheckpointAccount)
	if !ok || cpAcc.GetVolume() == nil {
		return nil
	}
	return provider_transfer.NewObjectStoreCheckpointLazy(r.b, cpAcc.TransferCheckpointObjectStoreID(), cpAcc.GetVolume().GetID())
}

// buildCheckpointStore creates a CheckpointStore from a session entry.
func buildCheckpointStore(
	ctx context.Context,
	b bus.Bus,
	entry *session.SessionListEntry,
) (provider_transfer.CheckpointStore, error) {
	// Read the checkpoint session's provider and account IDs.
	provRef := entry.GetSessionRef().GetProviderResourceRef()
	provID := provRef.GetProviderId()
	accountID := provRef.GetProviderAccountId()

	// Open that provider account.
	provAcc, provAccRef, err := provider.ExAccessProviderAccount(ctx, b, provID, accountID, false, nil)
	if err != nil {
		return nil, err
	}
	defer provAccRef.Release()

	// Build a checkpoint store for any account that exposes a local volume.
	cpAcc, ok := provAcc.(transferCheckpointAccount)
	if !ok || cpAcc.GetVolume() == nil {
		return nil, nil
	}
	return provider_transfer.NewObjectStoreCheckpointLazy(b, cpAcc.TransferCheckpointObjectStoreID(), cpAcc.GetVolume().GetID()), nil
}

// transferOwnerKey returns the key of the peer that owns the transferred
// Spaces: the source peer for MIGRATE, which copies the source keypair to the
// target, and the target peer otherwise.
func transferOwnerKey(
	ctx context.Context,
	mode provider_transfer.TransferMode,
	source provider_transfer.TransferSource,
	target provider_transfer.TransferTarget,
) (crypto.PrivKey, error) {
	// Pick the volume whose peer owns the transfer.
	vol := getTransferTargetVolume(target)
	if mode == provider_transfer.TransferMode_TransferMode_MIGRATE {
		vol = getTransferSourceVolume(source)
	}
	if vol == nil {
		return nil, errors.New("transfer account has no volume")
	}
	p, err := vol.GetPeer(ctx, true)
	if err != nil {
		return nil, err
	}
	return p.GetPrivKey(ctx)
}

// getTransferSourceVolume extracts the volume from a transfer source.
func getTransferSourceVolume(source provider_transfer.TransferSource) volume.Volume {
	switch s := source.(type) {
	case *provider_transfer.LocalTransferSource:
		return s.GetVolume()
	case *provider_transfer.SpacewaveTransferSource:
		return s.GetVolume()
	}
	return nil
}

// getTransferTargetVolume extracts the volume from a transfer target.
func getTransferTargetVolume(target provider_transfer.TransferTarget) volume.Volume {
	switch t := target.(type) {
	case *provider_transfer.LocalTransferTarget:
		return t.GetVolume()
	case *provider_transfer.SpacewaveTransferTarget:
		return t.GetVolume()
	}
	return nil
}
