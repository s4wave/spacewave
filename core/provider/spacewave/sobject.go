package provider_spacewave

import (
	"bytes"
	"cmp"
	"context"
	"path"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_org "github.com/s4wave/spacewave/sdk/org"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"github.com/sirupsen/logrus"
)

// SharedObject implements the sobject interface attached to sobjectTracker.
type SharedObject struct {
	// tkr retains the provider account and shared object state.
	tkr *sobjectTracker
	// ctx ends when the tracker stops this cloud SharedObject.
	ctx context.Context
	// blkStore stores the shared object blocks.
	blkStore bstore.BlockStore
	// host runs the cloud-backed shared object.
	host *cloudSOHost
	// privKey authenticates the local participant.
	privKey crypto.PrivKey
	// localPid identifies the local participant.
	localPid peer.ID
	// body drives the attached body for the mount's lifetime.
	body *sobject.BodyHost
}

// GetBus returns the bus used for the shared object.
func (s *SharedObject) GetBus() bus.Bus {
	return s.tkr.a.p.b
}

// GetPeerID returns the local peer id for the shared object.
func (s *SharedObject) GetPeerID() peer.ID {
	return s.localPid
}

// GetSharedObjectID returns the shared object id.
func (s *SharedObject) GetSharedObjectID() string {
	return s.tkr.id
}

// GetBlockStore returns the block store mounted along with the SharedObject.
func (s *SharedObject) GetBlockStore() bstore.BlockStore {
	return s.blkStore
}

// GetBackingVolume returns the volume that owns this SharedObject's storage.
func (s *SharedObject) GetBackingVolume() volume.Volume {
	return s.tkr.a.vol
}

// localStatePrefix returns the account object store prefix of the local
// state store storeID of the SharedObject id.
func localStatePrefix(id, storeID string) []byte {
	return []byte("so-local/" + id + "/" + storeID + "/")
}

// AccessLocalStateStore accesses kvtx operations for a local state store with
// the given ID.
func (s *SharedObject) AccessLocalStateStore(ctx context.Context, storeID string, released func()) (kvtx.Store, func(), error) {
	// Scope the account store to this SharedObject and store ID.
	if s.tkr.a.objStore == nil {
		return nil, nil, errors.New("account object store not ready")
	}
	store := kvtx_prefixer.NewPrefixer(s.tkr.a.objStore, localStatePrefix(s.tkr.id, storeID))

	// Call released when ctx ends, unless the caller releases first.
	if released == nil {
		return store, func() {}, nil
	}
	stop := context.AfterFunc(ctx, released)
	return store, func() { stop() }, nil
}

// GetSharedObjectState returns a snapshot of the shared object state.
func (s *SharedObject) GetSharedObjectState(ctx context.Context) (sobject.SharedObjectStateSnapshot, error) {
	// Wait for the host's first accepted state.
	stateCtr, relStateCtr, err := s.host.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer relStateCtr()
	soState, err := stateCtr.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}

	// Project it through the host's participant handle.
	return s.host.newSnapshot(soState), nil
}

// AccessSharedObjectState adds a reference to the state and returns the state
// container.
func (s *SharedObject) AccessSharedObjectState(ctx context.Context, released func()) (ccontainer.Watchable[sobject.SharedObjectStateSnapshot], func(), error) {
	return s.host.AccessSharedObjectSnapshot(), func() {}, nil
}

// AccessSharedObjectHealth retains the provider's health watch for this mount.
func (s *SharedObject) AccessSharedObjectHealth(ctx context.Context, released func()) (ccontainer.Watchable[*sobject.SharedObjectHealth], func(), error) {
	ref, err := s.tkr.ref.Await(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s.tkr.a.AccessSharedObjectHealth(ctx, ref, released)
}

// showReplay shows in the health what the body driver reports of this
// device's replay (SharedObjectHealth.WithReplay).
func (s *SharedObject) showReplay(r *sobject.BodyReport) {
	if s.tkr.healthCtr == nil {
		return
	}
	s.tkr.healthCtr.SwapValue(func(health *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
		return health.WithReplay(r)
	})
}

// SetBody waits for the previous body's release, then attaches the body the
// SharedObject agrees on until release. The mount drives the body through its
// replay, signs the checkpoints this device owes and votes in the group's
// decisions until stop joins them. release frees the claim after stop.
func (s *SharedObject) SetBody(ctx context.Context, body sobject.Body) (func(), func(), error) {
	return s.body.SetBody(ctx, body)
}

// QueueOperation signs op as the session peer and adds it to the operation
// set. It returns the operation's local ID and position once the state
// holding it is durably accepted for publication.
func (s *SharedObject) QueueOperation(ctx context.Context, op []byte) (string, *sobject.SOOperationPosition, error) {
	return s.host.addLocalOperation(ctx, s.tkr.a.le, s.tkr.a.sfs, s.privKey, op)
}

// QueueOperationWithReceipt signs through the provider host and supplies
// the signed identity before the provider state exposes it to replay.
func (s *SharedObject) QueueOperationWithReceipt(ctx context.Context, op []byte, receipt *sobject.SignedOperationReceipt) (string, *sobject.SOOperationPosition, error) {
	return s.GetSOHost().AddLocalOperationWithReceipt(ctx, s.tkr.a.le, s.tkr.a.sfs, s.privKey, op, receipt)
}

// sobjectTracker tracks a SharedObject in the ProviderAccount.
type sobjectTracker struct {
	// a is the provider account.
	a *ProviderAccount
	// id is the shared object ID.
	id string
	// ref is the reference to the shared object, set when instantiating the tracker.
	ref *promise.Promise[*sobject.SharedObjectRef]
	// sobjectProm is the sobject promise container.
	sobjectProm *promise.PromiseContainer[*SharedObject]
	// healthCtr contains the current shared object health snapshot.
	healthCtr *ccontainer.CContainer[*sobject.SharedObjectHealth]
	// peerHostCtr holds the current run's peer host, or nil between runs.
	peerHostCtr *ccontainer.CContainer[*sobjectPeerHost]
	// cloudHostCtr holds the current run's cloud host, or nil between runs.
	cloudHostCtr *ccontainer.CContainer[*cloudSOHost]
	// configBcast broadcasts when the cloud may hold a config this Session has
	// not seen: on a config notify, and on each new websocket connection.
	configBcast broadcast.Broadcast
}

// sobjectPeerHost is one tracker run's verified peer exchange contract. The
// run publishes it once its host receives events, before the mount is ready,
// so direct sync waits for no mount. Every import through host takes the
// cloud host's peer-import lock: it resolves initial authority, verifies,
// persists the verified cache and history, and only then publishes the state
// to watchers. A closed host refuses the import, and the run closes its host
// before the next run loads the cache, so a holder of an ended peer host
// writes nothing. SOPeerHost.tla models the contract.
type sobjectPeerHost struct {
	// ctx ends with the run that published the peer host.
	ctx context.Context
	// host is the run's state host.
	host *sobject.SOHost
	// privKey signs as the run's Session participant.
	privKey crypto.PrivKey
	// peerID is the participant peer ID of privKey.
	peerID peer.ID
}

// buildSharedObjectTracker builds a new sobjectTracker for a sobject id.
func (a *ProviderAccount) buildSharedObjectTracker(sobjectID string) (keyed.Routine, *sobjectTracker) {
	tracker := &sobjectTracker{
		a:           a,
		id:          sobjectID,
		ref:         promise.NewPromise[*sobject.SharedObjectRef](),
		sobjectProm: promise.NewPromiseContainer[*SharedObject](),
		healthCtr: ccontainer.NewCContainer[*sobject.SharedObjectHealth](
			sobject.NewSharedObjectLoadingHealth(
				sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
			),
		),
		peerHostCtr:  ccontainer.NewCContainer[*sobjectPeerHost](nil),
		cloudHostCtr: ccontainer.NewCContainer[*cloudSOHost](nil),
	}
	return tracker.executeSharedObjectTracker, tracker
}

// setHealth updates the current shared object health snapshot when tracking is
// enabled.
func (t *sobjectTracker) setHealth(health *sobject.SharedObjectHealth) {
	if t.healthCtr == nil {
		return
	}
	t.healthCtr.SetValue(health)
}

// executeSharedObjectTracker executes the sobjectTracker for the sobject.
func (t *sobjectTracker) executeSharedObjectTracker(rctx context.Context) (rerr error) {
	// Clear old state if any.
	t.sobjectProm.SetPromise(nil)
	t.setHealth(
		sobject.NewSharedObjectLoadingHealth(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
		),
	)
	defer func() {
		if rerr != nil && rerr != context.Canceled {
			t.setHealth(sobject.BuildSharedObjectHealthFromError(
				sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
				rerr,
			))
			t.sobjectProm.SetResult(nil, rerr)
		}
	}()

	// Scope the mount to a cancelable context and a tagged logger.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()
	le := t.a.le.WithField("sobject-id", t.id)
	le.Debug("mounting sobject")

	// Wait for the ref.
	sobjectRef, err := t.ref.Await(ctx)
	if err != nil {
		return err
	}

	return t.mountUntilRecovered(ctx, func() error {
		return t.executeSharedObjectMountAttempt(ctx, ctxCancel, le, sobjectRef)
	})
}

// configMayHaveChanged wakes a mount that waits to be admitted to the object.
func (t *sobjectTracker) configMayHaveChanged() {
	t.configBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// mountUntilRecovered runs attempt until it ends with anything other than a
// missing entity credential. That error is a state to wait in: it reaches the
// waiters, and the next attempt runs once an entity key unlocks or the config
// may have changed, since another Session of the account can enroll this one.
// Both watches are taken before each attempt, so a change during an attempt
// starts another.
func (t *sobjectTracker) mountUntilRecovered(ctx context.Context, attempt func() error) error {
	for {
		// Watch for whatever can admit this Session, then try.
		var configChanged, keysChanged <-chan struct{}
		t.configBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			configChanged = getWaitCh()
		})
		if store := t.a.GetEntityKeyStore(); store != nil {
			_, keysChanged = store.WatchUnlockedCount()
		}
		err := attempt()
		if !errors.Is(err, sobject.ErrSharedObjectRecoveryCredentialRequired) {
			return err
		}

		// Show the waiters what is missing until something changes.
		t.setHealth(sobject.BuildSharedObjectHealthFromError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
			err,
		))
		t.sobjectProm.SetResult(nil, err)
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-keysChanged:
		case <-configChanged:
		}

		// Drop the refusal before the health says loading, so a waiter that
		// sees it loading mounts the next attempt.
		t.sobjectProm.SetPromise(nil)
		t.setHealth(
			sobject.NewSharedObjectLoadingHealth(
				sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
			),
		)
	}
}

// executeSharedObjectMountAttempt mounts the block store and runs one cloud
// SharedObject host lifecycle for sobjectRef.
func (t *sobjectTracker) executeSharedObjectMountAttempt(
	ctx context.Context,
	ctxCancel context.CancelFunc,
	le *logrus.Entry,
	sobjectRef *sobject.SharedObjectRef,
) error {
	// Resolve the provider resource identifiers.
	provRef := sobjectRef.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()
	sharedObjectID := provRef.GetId()

	// Mount the block store.
	blkStore, blkStoreRef, err := bstore.ExMountBlockStore(
		ctx,
		t.a.p.b,
		NewBlockStoreRef(
			providerID,
			providerAccountID,
			sobjectRef.GetBlockStoreId(),
		),
		false,
		ctxCancel,
	)
	if err != nil {
		if isTerminalSharedObjectMountError(err) {
			return t.holdTerminalMountError(ctx, err)
		}
		return err
	}
	defer blkStoreRef.Release()
	le.Debug("mounted block store for sobject successfully")

	// The cloud host syncs through the cloud block store.
	cloudBlkStore, ok := blkStore.(*BlockStore)
	if !ok {
		return errors.New("unexpected block store type")
	}

	// Extract the session private key. Required for signing operations and decrypting grants.
	sessionCli, sessionPriv, sessionPeerID, err := t.a.getReadySessionClient(ctx)
	if err != nil {
		return err
	}

	// End this mount when its retained session signer is revoked.
	hostCtx, hostCancel := context.WithCancelCause(ctx)
	defer hostCancel(nil)
	go func() {
		select {
		case <-sessionCli.GetSessionSigner().Done():
			hostCancel(errSessionSignerRevoked)
		case <-hostCtx.Done():
		}
	}()

	// Wait for the object's previous run to close its host, even one of a key
	// removed and added again, so the load follows each of its writes. The
	// slot is left after host.close below, as the deferred calls run in
	// reverse.
	runSlot := t.a.sobjectRuns.take(sharedObjectID)
	defer runSlot.release()
	if err := runSlot.wait(hostCtx); err != nil {
		return err
	}

	// Load the verified cache. A failed read starts the host cold.
	verifiedCache, written, err := t.a.loadVerifiedSOStateCacheFrom(hostCtx, sharedObjectID)
	if err != nil {
		le.WithError(err).Warn("failed to load verified SO state cache")
	}
	cacheWriter := &verifiedSOCacheWriter{store: t.a.objStore, soID: sharedObjectID, onWritten: t.a.invalidateSelfEnrollmentEntry, written: written}
	readRetained := func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return t.a.readVerifiedSOHistoryEntry(ctx, sharedObjectID, hash)
	}

	// Trust the cache's config anchor without content only when it validates.
	anchor := false
	if verifiedCache != nil && cloudBlkStore.syncer.anchorBootstrap() {
		if err := validateVerifiedAnchor(hostCtx, sharedObjectID, verifiedCache, readRetained); err != nil {
			le.WithError(err).Warn("verified SO cache holds no valid anchor")
		} else {
			anchor = true
		}
	}

	// Create the host over the verified cache and its retained history.
	host := newCloudSOHost(
		le,
		sessionCli,
		sharedObjectID,
		t.a.accountID,
		t.a.wsTracker,
		sessionPriv,
		sessionPeerID,
		t.a.sfs,
		verifiedCache,
		cloudSOHostHooks{
			persistVerifiedStateCache: cacheWriter.write,
			prepareVerifiedStateCache: cacheWriter.prepare,
			loadedPosition:            volume.CaptureDurability(t.a.vol),
			readRetainedConfigChange:  readRetained,
			anchor:                    anchor,
			stateObserved: func(state *sobject.SOState) {
				// Ignore states without a readable checkpoint.
				checkpoint, err := state.GetCheckpointInner()
				if err != nil || checkpoint == nil {
					return
				}

				// Project the accepted checkpoint height into block sync telemetry.
				t.a.syncTelemetry.SetAcceptedCheckpoint(
					sobjectRef.GetBlockStoreId(),
					sharedObjectID,
					checkpoint.GetHeight(),
				)
			},
		},
		cloudBlkStore.syncer,
	)

	// Attach publication before starting the host and detach when the tracker returns.
	detachPublication := host.attachPublication()
	defer detachPublication()

	// Close the host before detaching it and before the run returns, so the
	// next run loads the cache after every write of this host.
	defer host.close()

	// Show the host's undecided configuration change in the health, and stop
	// before the run publishes its final health.
	t.cloudHostCtr.SetValue(host)
	defer t.cloudHostCtr.SetValue(nil)
	showCtx, showCancel := context.WithCancel(hostCtx)
	showDone := make(chan struct{})
	go func() {
		defer close(showDone)
		t.showConfigChange(showCtx, host)
	}()
	defer func() {
		showCancel()
		<-showDone
	}()

	// Run the host, publishing the SharedObject once its first state is ready.
	so := &SharedObject{
		tkr:      t,
		ctx:      hostCtx,
		blkStore: blkStore,
		host:     host,
		privKey:  sessionPriv,
		localPid: sessionPeerID,
	}
	so.body = sobject.NewBodyHost(le, so, so.showReplay, host.newBodyCheckpointer(sessionPriv, t.a.sfs))
	so.body.SetContext(hostCtx)
	defer t.sobjectProm.SetPromise(nil)

	// Withdraw the peer host before closing the host, and publish it once the
	// host receives events.
	defer t.peerHostCtr.SetValue(nil)
	started := func(ctx context.Context) {
		t.peerHostCtr.SetValue(&sobjectPeerHost{
			ctx:     ctx,
			host:    host.GetSOHost(),
			privKey: sessionPriv,
			peerID:  sessionPeerID,
		})
	}
	err = host.execute(hostCtx, started, func(ctx context.Context) error {
		// Restore this peer's membership, then publish the Space.
		if err := t.tryRecoverMissingSharedObjectPeer(ctx, sobjectRef, so, sessionCli); err != nil {
			return err
		}
		t.healthCtr.SwapValue(func(h *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
			return sobject.NewSharedObjectReadyHealth(
				sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
			).WithConfigChange(h.GetConfigChange())
		})
		t.sobjectProm.SetResult(so, nil)

		// Record missing participant accounts once the Space is usable.
		if err := t.fillParticipantAccounts(ctx, so, sessionCli); err != nil && ctx.Err() == nil {
			le.WithError(err).Warn("could not record participant accounts")
		}
		return nil
	})

	// Retry the mount with the slot's current signer after revocation.
	if ctx.Err() == nil && errors.Is(context.Cause(hostCtx), errSessionSignerRevoked) {
		return errSessionSignerRevoked
	}
	if isTerminalSharedObjectMountError(err) {
		return t.holdTerminalMountError(ctx, err)
	}
	return err
}

// showConfigChange projects where host's undecided configuration change
// stands into the health until ctx ends, then clears it. It wakes on each host
// broadcast and writes the health only when the change's step differs.
func (t *sobjectTracker) showConfigChange(ctx context.Context, host *cloudSOHost) {
	defer t.healthCtr.SwapValue(func(h *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
		return h.WithConfigChange(nil)
	})
	for {
		step, ch := host.configChangeState()
		t.healthCtr.SwapValue(func(h *sobject.SharedObjectHealth) *sobject.SharedObjectHealth {
			return h.WithConfigChange(step)
		})
		select {
		case <-ctx.Done():
			return
		case <-ch:
		}
	}
}

// RetrySharedObjectConfigChange runs the mounted object's undecided
// configuration change again at once, ending the wait after a failed attempt.
// It does nothing when the object is not mounted or no attempt waits.
func (a *ProviderAccount) RetrySharedObjectConfigChange(sharedObjectID string) {
	if tkr, ok := a.sobjects.GetKey(sharedObjectID); ok {
		if host := tkr.cloudHostCtr.GetValue(); host != nil {
			host.retryConfigNow()
		}
	}
}

// holdTerminalMountError delivers a terminal mount error to waiters while
// keeping the keyed routine alive so generic retry backoff does not recreate
// the same broken shared object mount on a timer.
func (t *sobjectTracker) holdTerminalMountError(
	ctx context.Context,
	err error,
) error {
	// Report the rejected mount through the provider account.
	if t.a != nil {
		t.a.reportClientError(
			ctx,
			clientErrorReportCodeSharedObjectInitialStateRejected,
			clientErrorReportComponentSharedObjectTracker,
			"shared_object",
			t.id,
			err.Error(),
		)
	}

	// Choose the retry action for a provider block and contact-owner otherwise.
	reason := sobject.SharedObjectHealthCommonReason_SHARED_OBJECT_HEALTH_COMMON_REASON_INITIAL_STATE_REJECTED
	hint := sobject.SharedObjectHealthRemediationHint_SHARED_OBJECT_HEALTH_REMEDIATION_HINT_CONTACT_OWNER
	if errors.Is(err, sobject.ErrResourceBlocked) {
		reason = sobject.SharedObjectHealthCommonReason_SHARED_OBJECT_HEALTH_COMMON_REASON_RESOURCE_BLOCKED
		hint = sobject.SharedObjectHealthRemediationHint_SHARED_OBJECT_HEALTH_REMEDIATION_HINT_RETRY
	}

	// Publish the closed health and fail waiters with it attached.
	t.setHealth(
		sobject.NewSharedObjectClosedHealth(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT,
			reason,
			hint,
			err.Error(),
		),
	)
	t.sobjectProm.SetResult(nil, sobject.NewSharedObjectHealthError(t.healthCtr.GetValue(), err))

	// Hold the routine until its context ends so retry backoff does not remount.
	<-ctx.Done()
	return context.Canceled
}

// MountSharedObject attempts to mount a SharedObject returning the sobject and
// a release function.
func (a *ProviderAccount) MountSharedObject(ctx context.Context, ref *sobject.SharedObjectRef, released func()) (sobject.SharedObject, func(), error) {
	// Validate the ref and retain its tracker.
	if err := ref.Validate(); err != nil {
		return nil, nil, err
	}
	sobjectID := ref.GetProviderResourceRef().GetId()
	tkrRef, tkr, _ := a.sobjects.AddKeyRef(sobjectID)

	// Set the ref in the tracker if not set.
	tkr.ref.SetResult(ref, nil)

	// Await the sobject handle to be ready.
	ws, err := tkr.sobjectProm.Await(ctx)
	if err != nil {
		tkrRef.Release()
		return nil, nil, err
	}
	if released == nil || cloudWriteBarrierOff {
		return ws, tkrRef.Release, nil
	}

	// Report the handle released once its run ends, such as after a restart
	// in place, so the caller remounts instead of writing to a closed host.
	stop := context.AfterFunc(ws.ctx, released)
	return ws, func() {
		stop()
		tkrRef.Release()
	}, nil
}

// AccessSharedObjectHealth adds a reference to shared object health by ref.
func (a *ProviderAccount) AccessSharedObjectHealth(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	released func(),
) (ccontainer.Watchable[*sobject.SharedObjectHealth], func(), error) {
	// Retain the ref's tracker and return its health until released.
	if err := ref.Validate(); err != nil {
		return nil, nil, err
	}
	sobjectID := ref.GetProviderResourceRef().GetId()
	tkrRef, tkr, _ := a.sobjects.AddKeyRef(sobjectID)
	tkr.ref.SetResult(ref, nil)
	return tkr.healthCtr, func() {
		tkrRef.Release()
		if released != nil {
			released()
		}
	}, nil
}

// CreateSharedObject creates a new shared object with the given details.
func (a *ProviderAccount) CreateSharedObject(
	ctx context.Context, id string, meta *sobject.SharedObjectMeta, ownerType, ownerID string,
) (*sobject.SharedObjectRef, error) {
	// Resolve the owner and display fields from the metadata.
	if err := meta.Validate(); err != nil {
		return nil, err
	}
	ownerType, ownerID = a.normalizeSharedObjectCreateOwner(ownerType, ownerID)
	displayName := getSharedObjectDisplayName(meta)
	objectType := meta.GetBodyType()

	// Create the object in the Cloud catalog.
	cli, sessionPriv, _, err := a.getReadySessionClient(ctx)
	if err != nil {
		return nil, err
	}
	if err := cli.CreateSharedObject(
		ctx,
		id,
		displayName,
		objectType,
		ownerType,
		ownerID,
		meta.GetAccountPrivate(),
	); err != nil {
		return nil, err
	}

	// Initialize the object with the same authorized Session that created it.
	// A catalog entry without a genesis config admits no participant, not even
	// its owner, so delete the entry when initialization fails for a reason
	// other than a conflict.
	le := a.le.WithField("sobject-id", id)
	username, err := a.getUsername(ctx)
	if err == nil {
		err = initializeCloudSharedObjectState(ctx, cli, le, a.accountID, username, id, sessionPriv, a.sfs, objectType == space.SpaceBodyType)
		err = errors.Wrap(err, "init shared object state")
	}
	if err != nil {
		// A conflict means another creator of the same ID initialized the
		// object first, so it is not this create's to delete.
		if IsCloudErrorStatus(err, 409) {
			return nil, err
		}
		if derr := a.DeleteSharedObject(ctx, id); derr != nil {
			le.WithError(derr).Warn("unable to delete uninitialized shared object")
		}
		return nil, err
	}
	ref := a.buildSharedObjectRef(id)

	// Creation enters the cloud catalog before its root is initialized. An
	// enrollment sweep can mount that empty state while the Session WebSocket
	// is still connecting, so publish the completed write to that existing host.
	if _, mounted := a.sobjects.GetKey(id); mounted {
		object, release, err := a.MountSharedObject(ctx, ref, nil)
		if err != nil {
			return nil, err
		}
		defer release()
		host := object.(*SharedObject).host
		if host.getCachedState().GetCheckpoint().SizeVT() == 0 {
			if err := host.pullState(ctx, SeedReasonMutation); err != nil {
				return nil, errors.Wrap(err, "publish initialized shared object")
			}
		}
	}

	// Cache the new object's metadata and list entry.
	a.SetSharedObjectMetadata(id, &api.SpaceMetadataResponse{
		OwnerType:   ownerType,
		OwnerId:     ownerID,
		DisplayName: displayName,
		ObjectType:  objectType,
	})
	a.cacheSharedObjectListEntry(&sobject.SharedObjectListEntry{
		Ref:    ref.CloneVT(),
		Meta:   meta.CloneVT(),
		Source: "created",
	})
	return ref, nil
}

func (a *ProviderAccount) normalizeSharedObjectCreateOwner(
	ownerType string,
	ownerID string,
) (string, string) {
	if ownerType == sobject.OwnerTypeOrganization {
		return ownerType, ownerID
	}
	if ownerType == sobject.OwnerTypeAccount && ownerID != "" {
		return ownerType, ownerID
	}
	return sobject.OwnerTypeAccount, a.accountID
}

// buildSharedObjectRef constructs a SharedObjectRef for the given shared object
// ID.
func (a *ProviderAccount) buildSharedObjectRef(id string) *sobject.SharedObjectRef {
	providerID := a.p.info.GetProviderId()
	providerAccountID := a.accountID
	blockStoreID := SobjectBlockStoreID(id)
	return sobject.NewSharedObjectRef(providerID, providerAccountID, id, blockStoreID)
}

// cacheSharedObjectListEntry adds entry to the loaded catalog, or updates the
// entry with its ID, before the next full refresh arrives from the cloud. A
// created entry stays until a snapshot taken after its create decides it
// (createdSharedObjects). Before the catalog loads it writes nothing: nil
// means loading, and a one-entry list would claim the catalog complete. The
// first snapshot lists the entry once the cloud holds it.
func (a *ProviderAccount) cacheSharedObjectListEntry(
	entry *sobject.SharedObjectListEntry,
) {
	// Ignore an entry without an ID.
	if entry.GetRef().GetProviderResourceRef().SizeVT() == 0 {
		return
	}
	soID := entry.GetRef().GetProviderResourceRef().GetId()
	if soID == "" {
		return
	}

	// Number a create after the cloud's reply, before the cache write.
	var seq uint64
	if entry.GetSource() == "created" {
		seq = a.soCreated.seq.Add(1)
	}

	// Update the cached entry in place or append it.
	a.soListCtr.SwapValue(func(list *sobject.SharedObjectList) *sobject.SharedObjectList {
		// Leave a catalog that has not loaded.
		if list == nil {
			return nil
		}
		if seq != 0 {
			a.soCreated.add(soID, seq)
		}

		// Merge into an existing entry with the same ID.
		next := list.CloneVT()
		for _, existing := range next.GetSharedObjects() {
			if existing.GetRef().GetProviderResourceRef().GetId() == soID {
				if entry.GetMeta().SizeVT() != 0 {
					existing.Meta = entry.GetMeta().CloneVT()
				}
				if entry.GetSource() != "" {
					existing.Source = entry.GetSource()
				}
				return next
			}
		}

		// Otherwise append the entry.
		next.SharedObjects = append(next.SharedObjects, entry.CloneVT())
		return next
	})
	a.selfEnrollmentRefresh.Trigger()
}

// PatchSharedObjectListMetadata updates cached list display metadata for an SO.
func (a *ProviderAccount) PatchSharedObjectListMetadata(
	soID string,
	metadata *api.SpaceMetadataResponse,
) {
	meta, ok := sharedObjectListMetaFromMetadata(metadata)
	if soID == "" || !ok {
		return
	}

	a.soListCtr.SwapValue(func(list *sobject.SharedObjectList) *sobject.SharedObjectList {
		if list == nil {
			return nil
		}
		next := list.CloneVT()
		for _, existing := range next.GetSharedObjects() {
			if existing.GetRef().GetProviderResourceRef().GetId() != soID {
				continue
			}
			existing.Meta = meta.CloneVT()
			return next
		}
		return list
	})
	a.selfEnrollmentRefresh.Trigger()
}

// RemoveSharedObjectListEntry removes a deleted shared object from the cached
// list.
func (a *ProviderAccount) RemoveSharedObjectListEntry(
	soID string,
) {
	// Drop the entry from the cached list.
	if soID == "" {
		return
	}
	match := func(entry *sobject.SharedObjectListEntry) bool {
		return entry.GetRef().GetProviderResourceRef().GetId() == soID
	}
	a.soListCtr.SwapValue(func(list *sobject.SharedObjectList) *sobject.SharedObjectList {
		// Forget the create's number, then drop any entry.
		delete(a.soCreated.entries, soID)
		if !slices.ContainsFunc(list.GetSharedObjects(), match) {
			return list
		}
		next := list.CloneVT()
		next.SharedObjects = slices.DeleteFunc(next.SharedObjects, match)
		return next
	})
	a.selfEnrollmentRefresh.Trigger()
}

// settleCreatedSharedObjectListEntry clears the created source of soID's
// cached entry, so the next cloud list snapshot decides whether it stays.
func (a *ProviderAccount) settleCreatedSharedObjectListEntry(soID string) {
	a.soListCtr.SwapValue(func(list *sobject.SharedObjectList) *sobject.SharedObjectList {
		// Forget the create's number, then clear the created source.
		delete(a.soCreated.entries, soID)
		for i, entry := range list.GetSharedObjects() {
			if entry.GetRef().GetProviderResourceRef().GetId() != soID || entry.GetSource() != "created" {
				continue
			}
			next := list.CloneVT()
			next.SharedObjects[i].Source = ""
			return next
		}
		return list
	})
}

// sharedObjectListMetaFromMetadata builds typed metadata for a supported
// object.
func sharedObjectListMetaFromMetadata(
	metadata *api.SpaceMetadataResponse,
) (*sobject.SharedObjectMeta, bool) {
	if metadata == nil {
		return nil, false
	}
	switch metadata.GetObjectType() {
	case space.SpaceBodyType:
		meta, err := space.NewSharedObjectMeta(metadata.GetDisplayName())
		return meta, err == nil
	case s4wave_org.OrgBodyType:
		return s4wave_org.NewOrgSharedObjectMeta(metadata.GetDisplayName()), true
	default:
		return nil, false
	}
}

// getSharedObjectDisplayName extracts the display name from a space SO's
// metadata.
func getSharedObjectDisplayName(meta *sobject.SharedObjectMeta) string {
	if meta.GetBodyType() != space.SpaceBodyType {
		return ""
	}

	spaceMeta := &space.SpaceSoMeta{}
	if err := spaceMeta.UnmarshalVT(meta.GetBodyMeta()); err != nil {
		return ""
	}

	return spaceMeta.GetName()
}

// CreateDisplayName returns the display name the cloud stores for a Space
// created from meta: its own name, or "Untitled Space" for an unnamed Space,
// since the cloud refuses a Space with an empty name. Other objects have
// none.
func CreateDisplayName(meta *sobject.SharedObjectMeta) string {
	name := getSharedObjectDisplayName(meta)
	if name == "" && meta.GetBodyType() == space.SpaceBodyType {
		name = "Untitled Space"
	}
	return name
}

// DeleteSharedObject deletes the shared object with the given ID. It returns an
// error that is sobject.ErrSharedObjectNotFound when the cloud no longer has it.
func (a *ProviderAccount) DeleteSharedObject(ctx context.Context, id string) error {
	// Delete the SharedObject in the cloud.
	le := a.le.WithField("sobject-id", id)
	cli, _, _, err := a.getReadySessionClient(ctx)
	if err != nil {
		return err
	}
	data, err := cli.doDelete(ctx, path.Join("/api/sobject", id, "delete"), SeedReasonMutation)
	if clouderror.IsNotFound(err) {
		return errors.Wrap(sobject.ErrSharedObjectNotFound, err.Error())
	}
	if err != nil {
		return errors.Wrap(err, "delete shared object")
	}
	var resp api.DeleteSObjectResponse
	if err := resp.UnmarshalVT(data); err != nil {
		return errors.Wrap(err, "unmarshal delete shared object response")
	}

	// Drop what the account keeps locally for it.
	a.forgetDeletedSharedObject(ctx, id, le)
	return nil
}

// forgetDeletedSharedObject drops what the account keeps locally for a shared
// object the cloud deleted: its metadata, list entry and mount, its verified
// cache with any work still pending publication, and the GC roots of its
// block store. The cloud no longer accepts that work, so nothing would ever
// publish or drop it. The caller has proven the deletion: the cloud answered
// its delete request, or refused a fresh read of a noticed one. With
// SPACEWAVE_DELETED_SO_CACHE=keep the verified cache stays.
func (a *ProviderAccount) forgetDeletedSharedObject(ctx context.Context, id string, le *logrus.Entry) {
	// Unmount first, so the host writes its cache no more.
	a.DeleteSharedObjectMetadata(id)
	a.RemoveSharedObjectListEntry(id)
	if a.sobjects != nil {
		a.sobjects.RemoveKey(id)
	}
	if !deletedSOCacheKept() {
		if err := a.deleteVerifiedSOStateCache(ctx, id); err != nil {
			le.WithError(err).Warn("failed to delete the deleted shared object's verified cache")
		}
	}
	a.removeSharedObjectGCRefs(ctx, id, le)
	a.triggerGCCleanup()
}

// AccessSharedObjectList adds a reference to the list of shared objects and
// returns the container.
func (a *ProviderAccount) AccessSharedObjectList(ctx context.Context, released func()) (ccontainer.Watchable[*sobject.SharedObjectList], func(), error) {
	ref := a.soListRc.AddRef(nil)
	return a.soListCtr, ref.Release, nil
}

// hasSOListAccess checks if the subscription status allows SO list access.
func hasSOListAccess(
	subStatus s4wave_provider_spacewave.BillingStatus,
) bool {
	switch subStatus {
	case s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
		s4wave_provider_spacewave.BillingStatus_BillingStatus_TRIALING,
		s4wave_provider_spacewave.BillingStatus_BillingStatus_PAST_DUE,
		s4wave_provider_spacewave.BillingStatus_BillingStatus_CANCELED:
		return true
	default:
		return false
	}
}

// RefreshSharedObjectList fetches a fresh shared object list snapshot.
// Returns once the fetched snapshot is stored.
func (a *ProviderAccount) RefreshSharedObjectList(ctx context.Context) error {
	if !a.hasSharedObjectListAccess() {
		if _, err := a.GetAccountState(ctx); err != nil {
			return err
		}
		if !a.hasSharedObjectListAccess() {
			a.soListCtr.SetValue(&sobject.SharedObjectList{State: sobject.SharedObjectListState_SharedObjectListState_CONFIRMED})
			a.selfEnrollmentRefresh.Trigger()
			return nil
		}
	}
	return a.fetchSharedObjectList(ctx)
}

// HasCachedSharedObject returns true when the cached SO list already contains
// the given shared object ID.
func (a *ProviderAccount) HasCachedSharedObject(soID string) bool {
	// Search the cached list for the ID.
	if soID == "" {
		return false
	}
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() == soID {
			return true
		}
	}
	return false
}

// fetchSharedObjectList fetches the shared object list from the server and
// updates the persistent container.
func (a *ProviderAccount) fetchSharedObjectList(ctx context.Context) error {
	// Fetch and decode the cloud list, reading the create counter first so
	// the merge knows which creates the snapshot may predate.
	cli := a.currentSessionClient()
	if cli == nil {
		return errors.New("Session is not available to list shared objects")
	}
	since := a.soCreated.seq.Load()
	listData, err := cli.ListSharedObjects(ctx)
	if err != nil {
		return err
	}
	list, err := DecodeSharedObjectList(listData, a.p.info.GetProviderId())
	if err != nil {
		return err
	}

	// Store it, keeping created entries the snapshot may predate, and mark
	// cached metadata the snapshot shows changed as stale.
	a.soListCtr.SwapValue(func(cached *sobject.SharedObjectList) *sobject.SharedObjectList {
		return a.soCreated.merge(list, cached, since)
	})
	a.selfEnrollmentRefresh.Trigger()
	a.reconcileSharedObjectMetadata(list)
	return nil
}

// DecodeSharedObjectList decodes a cloud shared object list response.
//
// The cloud response omits provider_id since the server is not aware of the
// client's configured provider identifier. Entries missing it are filled in
// with providerID so ref.Validate() succeeds downstream. The list is marked
// confirmed, since the cloud sent it.
func DecodeSharedObjectList(data []byte, providerID string) (*sobject.SharedObjectList, error) {
	// Decode the list, confirmed.
	list := &sobject.SharedObjectList{}
	if err := list.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal shared object list")
	}
	list.State = sobject.SharedObjectListState_SharedObjectListState_CONFIRMED

	// Fill in the provider ID the cloud omits.
	for _, entry := range list.GetSharedObjects() {
		prr := entry.GetRef().GetProviderResourceRef()
		if prr != nil && prr.GetProviderId() == "" {
			prr.ProviderId = providerID
		}
	}
	return list, nil
}

// SobjectBlockStoreID returns the block store ID for a shared object.
// Block stores backing a shared object share the shared object's ULID
// verbatim. No prefix is added.
func SobjectBlockStoreID(soID string) string {
	return soID
}

// SharedObjectBlockStoreID returns the block store ID for a shared object.
func (a *ProviderAccount) SharedObjectBlockStoreID(soID string) string {
	return SobjectBlockStoreID(soID)
}

// AddParticipant adds a participant to the shared object, raising a lower role
// and never lowering one. It returns the grant it made, nil when the peer
// already held one, the outcome and the role the peer holds after the call.
// username is the provider username of entityID. The username fills a missing
// username on an existing participant.
func (s *SharedObject) AddParticipant(
	ctx context.Context,
	targetPeerIDStr string,
	targetPub crypto.PubKey,
	role sobject.SOParticipantRole,
	entityID string,
	username string,
) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
	return s.AddParticipantWithBundle(ctx, targetPeerIDStr, targetPub, nil, role, entityID, username)
}

// AddParticipantWithBundle behaves like AddParticipant, wrapping the target's
// grant with X-Wing hybrid PQ KEM and recording targetBundle in the config
// change when targetBundle is provided.
func (s *SharedObject) AddParticipantWithBundle(
	ctx context.Context,
	targetPeerIDStr string,
	targetPub crypto.PubKey,
	targetBundle *peer.PeerKeyBundle,
	role sobject.SOParticipantRole,
	entityID string,
	username string,
) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
	// Reject roles a participant add may not grant.
	if err := sobject.ValidateSOParticipantRole(role, false); err != nil {
		return nil, 0, 0, err
	}

	// Serialize the complete participant mutation with other local writes.
	var grant *sobject.SOGrant
	var outcome sobject.SOParticipantAddOutcome
	var held sobject.SOParticipantRole
	err := s.host.withConfigWriter(ctx, func() error {
		var err error
		grant, outcome, held, err = s.addParticipantLocked(ctx, targetPeerIDStr, targetPub, targetBundle, role, entityID, username)
		return err
	})
	return grant, outcome, held, err
}

// addParticipantLocked writes the participant mutation while the host holds its write lock.
func (s *SharedObject) addParticipantLocked(
	ctx context.Context,
	targetPeerIDStr string,
	targetPub crypto.PubKey,
	targetBundle *peer.PeerKeyBundle,
	role sobject.SOParticipantRole,
	entityID string,
	username string,
) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
	// Connect the write session after the host acquires its write lock.
	cli, err := s.getReadyWriteSessionClient(ctx)
	if err != nil {
		return nil, 0, 0, err
	}

	// Write the change against the latest config, retrying on a conflict.
	for attempt := range maxWriteRetries {
		// Load the latest config and key epochs.
		state, currentCfg, epochs, err := s.loadLatestConfigState(ctx)
		if err != nil {
			return nil, 0, 0, err
		}

		// Find the participant and whether it lacks the role, entity or username.
		participantIdx := slices.IndexFunc(currentCfg.GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
			return p.GetPeerId() == targetPeerIDStr
		})
		participantExists := participantIdx >= 0
		participantNeedsUpdate := false
		var heldBefore sobject.SOParticipantRole
		if participantExists {
			current := currentCfg.GetParticipants()[participantIdx]
			heldBefore = current.GetRole()
			participantNeedsUpdate = heldBefore < role ||
				(current.GetEntityId() == "" && entityID != "") ||
				(current.GetUsername() == "" && username != "")
		}
		outcome := sobject.ParticipantAddOutcome(heldBefore, role)
		held := max(heldBefore, role)

		// Return early when the participant and its grant are current.
		epoch := currentEpochWithFallback(state, epochs)
		if epoch == nil {
			return nil, 0, 0, errors.New("current key epoch missing")
		}
		grantExists := epoch.FindGrant(targetPeerIDStr) != nil
		if participantExists && !participantNeedsUpdate && grantExists {
			return nil, outcome, held, nil
		}

		// Recover the read key from the local grant.
		localGrant := epoch.FindGrant(s.localPid.String())
		if localGrant == nil {
			return nil, 0, 0, errors.New("local grant not found")
		}

		// Decrypt the existing grant to obtain the key the new peer needs.
		grantInner, err := localGrant.DecryptInnerData(s.privKey, s.GetSharedObjectID())
		if err != nil {
			return nil, 0, 0, errors.Wrap(err, "decrypt local grant")
		}

		// Build a participant change only when its authority or identity needs updating.
		var entry *sobject.SOConfigChange
		if !participantExists || participantNeedsUpdate {
			nextCfg := currentCfg.CloneVT()
			nextParticipant := &sobject.SOParticipantConfig{
				PeerId:   targetPeerIDStr,
				Role:     held,
				EntityId: entityID,
				Username: username,
			}
			if participantExists {
				currentParticipant := currentCfg.GetParticipants()[participantIdx]
				if nextParticipant.GetEntityId() == "" {
					nextParticipant.EntityId = currentParticipant.GetEntityId()
				}
				if nextParticipant.GetUsername() == "" {
					nextParticipant.Username = currentParticipant.GetUsername()
				}
				nextCfg.Participants[participantIdx] = nextParticipant
			} else {
				nextCfg.Participants = append(nextCfg.Participants, nextParticipant)
			}
			var keyBundles []*peer.PeerKeyBundle
			if targetBundle.SizeVT() != 0 {
				keyBundles = []*peer.PeerKeyBundle{targetBundle}
			}
			entry, err = sobject.BuildSOConfigChangeWithBundles(
				s.GetSharedObjectID(),
				currentCfg,
				nextCfg,
				sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
				s.privKey,
				nil,
				keyBundles,
			)
			if err != nil {
				return nil, 0, 0, errors.Wrap(err, "build config change")
			}
		}

		// Create the target peer's grant only when it is missing.
		var grant *sobject.SOGrant
		if !grantExists {
			if targetBundle.SizeVT() != 0 {
				bundlePub, targetKem, verifyErr := targetBundle.Verify()
				if verifyErr != nil {
					return nil, 0, 0, errors.Wrap(verifyErr, "verify target key bundle")
				}
				if targetPub != nil && !bundlePub.Equals(targetPub) {
					return nil, 0, 0, errors.New("target key bundle does not match target public key")
				}
				targetPeerID, idErr := peer.IDFromBundle(targetBundle)
				if idErr != nil {
					return nil, 0, 0, errors.Wrap(idErr, "derive target bundle peer ID")
				}
				if targetPeerID.String() != targetPeerIDStr {
					return nil, 0, 0, errors.New("target key bundle does not match target peer ID")
				}
				grant, err = sobject.EncryptSOGrantWithKem(
					s.privKey,
					targetPeerID,
					targetKem,
					s.GetSharedObjectID(),
					grantInner,
				)
			} else {
				grant, err = sobject.EncryptSOGrant(
					s.privKey,
					targetPub,
					s.GetSharedObjectID(),
					grantInner,
				)
			}
			if err != nil {
				return nil, 0, 0, errors.Wrap(err, "encrypt grant for target peer")
			}
			epoch.Grants = append(epoch.GetGrants(), grant)
		}

		// Publish an epoch only when this attempt added a grant.
		var postedEpoch *sobject.SOKeyEpoch
		if !grantExists {
			if err := s.host.checkKeyEpochRoom(epoch); err != nil {
				return nil, 0, 0, err
			}
			postedEpoch = epoch
		}

		// Seal recovery envelopes for the authority this attempt publishes.
		recoveryCfg, err := recoveryConfigSnapshot(currentCfg, entry)
		if err != nil {
			return nil, 0, 0, errors.Wrap(err, "build recovery config snapshot")
		}
		recoveryKeyEpoch := epoch.GetEpoch()
		recoveryEnvelopes, err := s.buildRecoveryEnvelopesForConfig(
			ctx,
			cli,
			epoch,
			recoveryCfg,
			recoveryKeyEpoch,
		)
		if err != nil {
			var missingErr *missingRecoveryKeypairsError
			if !errors.As(err, &missingErr) || missingErr.entityID != entityID ||
				sobject.CanReadState(readableParticipantRoleForEntity(currentCfg, entityID)) {
				return nil, 0, 0, err
			}
			recoveryEnvelopes, err = s.buildRecoveryEnvelopesForConfig(
				ctx,
				cli,
				epoch,
				recoveryConfigWithoutEntity(recoveryCfg, entityID),
				recoveryKeyEpoch,
			)
			if err != nil {
				return nil, 0, 0, err
			}
		}

		// Publish the participant change or the missing grant, retrying conflicts.
		if entry != nil {
			err := s.host.commitConfigState(ctx, cli, entry, nil, postedEpoch, recoveryEnvelopes)
			if err != nil {
				if !isConfigConflict(err) || attempt+1 == maxWriteRetries {
					return nil, 0, 0, err
				}
				continue
			}
		} else if postedEpoch != nil {
			if err := cli.PostKeyEpoch(
				ctx,
				s.GetSharedObjectID(),
				epoch,
				recoveryEnvelopes,
			); err != nil {
				var ce *cloudError
				if !errors.As(err, &ce) || ce.StatusCode != 409 || attempt+1 == maxWriteRetries {
					return nil, 0, 0, err
				}
				continue
			}
		}
		if entry == nil && postedEpoch != nil {
			s.host.applyKeyEpoch(ctx, postedEpoch)
		}

		// Return the granted role and grant after local acceptance.
		return grant, outcome, held, nil
	}

	// Report exhaustion of the existing conflict retry budget.
	return nil, 0, 0, errors.New("add participant failed after max retries due to config conflicts")
}

func (s *SharedObject) getReadyWriteSessionClient(ctx context.Context) (*SessionClient, error) {
	cli, _, _, err := s.tkr.a.getReadySessionClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli, nil
}

// currentEpochWithFallback returns a copy of the newest key epoch held by
// state or listed in epochs, which ascend by epoch.
func currentEpochWithFallback(state *sobject.SOState, epochs []*sobject.SOKeyEpoch) *sobject.SOKeyEpoch {
	current := state.CurrentKeyEpoch()
	if n := len(epochs); n != 0 && (current == nil || epochs[n-1].GetEpoch() > current.GetEpoch()) {
		current = epochs[n-1]
	}
	return current.CloneVT()
}

// configWithConfigChangeHash returns the config of entry stamped with the
// entry's chain hash and seqno.
func configWithConfigChangeHash(
	entry *sobject.SOConfigChange,
) (*sobject.SharedObjectConfig, error) {
	// Hash the entry and stamp a copy of its config.
	if entry.GetConfig().SizeVT() == 0 {
		return nil, errors.New("config change entry is required")
	}
	hash, err := sobject.HashSOConfigChange(entry)
	if err != nil {
		return nil, err
	}
	cfg := entry.GetConfig().CloneVT()
	cfg.ConfigChainSeqno = entry.GetConfigSeqno()
	cfg.ConfigChainHash = hash
	return cfg, nil
}

// recoveryConfigSnapshot returns the config entry produces, or currentCfg
// when entry is nil.
func recoveryConfigSnapshot(
	currentCfg *sobject.SharedObjectConfig,
	entry *sobject.SOConfigChange,
) (*sobject.SharedObjectConfig, error) {
	if entry == nil {
		if currentCfg == nil {
			return nil, errors.New("current config is required")
		}
		return currentCfg, nil
	}
	return configWithConfigChangeHash(entry)
}

// recoveryConfigWithoutEntity returns a copy of cfg without the participants
// of entityID.
func recoveryConfigWithoutEntity(
	cfg *sobject.SharedObjectConfig,
	entityID string,
) *sobject.SharedObjectConfig {
	// Copy the config, keeping the other entities' participants.
	if cfg == nil || entityID == "" {
		return cfg
	}
	next := cfg.CloneVT()
	participants := next.GetParticipants()
	filtered := make([]*sobject.SOParticipantConfig, 0, len(participants))
	for _, participant := range participants {
		if participant.GetEntityId() == entityID {
			continue
		}
		filtered = append(filtered, participant)
	}
	next.Participants = filtered
	return next
}

// decryptLocalGrantInner decrypts the session peer's grant in epoch.
func (s *SharedObject) decryptLocalGrantInner(epoch *sobject.SOKeyEpoch) (*sobject.SOGrantInner, error) {
	// Find and decrypt the session peer's grant.
	localGrant := epoch.FindGrant(s.localPid.String())
	if localGrant == nil {
		return nil, errors.New("local grant not found")
	}
	grantInner, err := localGrant.DecryptInnerData(
		s.privKey,
		s.GetSharedObjectID(),
	)
	if err != nil {
		return nil, errors.Wrap(err, "decrypt local grant")
	}
	return grantInner, nil
}

// buildRecoveryEnvelopesForConfig seals the local grant of epoch into recovery
// envelopes for the entities of recoveryCfg.
func (s *SharedObject) buildRecoveryEnvelopesForConfig(
	ctx context.Context,
	cli *SessionClient,
	epoch *sobject.SOKeyEpoch,
	recoveryCfg *sobject.SharedObjectConfig,
	recoveryKeyEpoch uint64,
) ([]*sobject.SOEntityRecoveryEnvelope, error) {
	// Seal the local grant for the config's entities.
	grantInner, err := s.decryptLocalGrantInner(epoch)
	if err != nil {
		return nil, err
	}
	recoveryEnvelopes, err := buildSORecoveryEnvelopes(
		ctx,
		cli,
		s.GetSharedObjectID(),
		recoveryCfg,
		recoveryKeyEpoch,
		grantInner,
	)
	if err != nil {
		return nil, errors.Wrap(err, "build recovery envelopes")
	}
	return recoveryEnvelopes, nil
}

// cloneVTSlice deep-copies a slice of VT-clonable proto messages.
func cloneVTSlice[T interface{ CloneVT() T }](items []T) []T {
	cloned := make([]T, 0, len(items))
	for _, item := range items {
		cloned = append(cloned, item.CloneVT())
	}
	return cloned
}

// mergeSOKeyEpochs returns a copy of epochs, which ascend by epoch, with next
// added or replacing the epoch of the same number.
func mergeSOKeyEpochs(epochs []*sobject.SOKeyEpoch, next *sobject.SOKeyEpoch) []*sobject.SOKeyEpoch {
	// Replace the epoch of the same number, or insert next in order.
	cloned := cloneVTSlice(epochs)
	if next == nil {
		return cloned
	}
	i, ok := slices.BinarySearchFunc(cloned, next.GetEpoch(), func(e *sobject.SOKeyEpoch, n uint64) int {
		return cmp.Compare(e.GetEpoch(), n)
	})
	if ok {
		cloned[i] = next.CloneVT()
		return cloned
	}
	return slices.Insert(cloned, i, next.CloneVT())
}

// loadLatestConfigState pulls the latest state and returns it with its config
// stamped by the verified chain head and the verified key epochs.
func (s *SharedObject) loadLatestConfigState(ctx context.Context) (*sobject.SOState, *sobject.SharedObjectConfig, []*sobject.SOKeyEpoch, error) {
	// Pull and read the current state.
	if err := s.host.pullState(ctx, SeedReasonReconnect); err != nil {
		return nil, nil, nil, errors.Wrap(err, "pull latest SO state")
	}
	state, err := s.host.getHostState(ctx)
	if err != nil {
		return nil, nil, nil, errors.Wrap(err, "get current SO state")
	}

	// Copy the state's config.
	currentCfg := &sobject.SharedObjectConfig{}
	if cfg := state.GetConfig(); cfg.SizeVT() != 0 {
		currentCfg = cfg.CloneVT()
	}

	// Snapshot the verified chain head and key epochs.
	lastHash, lastSeqno, epochs := s.host.snapshotVerifiedConfig()

	// Sync the chain when it is behind the state, then snapshot again.
	currentHash := currentCfg.GetConfigChainHash()
	currentSeqno := currentCfg.GetConfigChainSeqno()
	if shouldSyncVerifiedConfigChain(currentHash, currentSeqno, lastHash, lastSeqno) {
		if err := s.host.syncConfigChain(ctx, currentHash); err != nil {
			return nil, nil, nil, errors.Wrap(err, "sync config chain")
		}
		lastHash, lastSeqno, epochs = s.host.snapshotVerifiedConfig()
	}
	if len(lastHash) != 0 {
		currentCfg.ConfigChainHash = bytes.Clone(lastHash)
		currentCfg.ConfigChainSeqno = lastSeqno
	}

	return state, currentCfg, epochs, nil
}

// PullLatestState brings the held state and config up to what the cloud holds.
// A mount is ready from its local cache and pulls in the background, so a caller
// that must know who has access now calls this before it reads the host state.
func (s *SharedObject) PullLatestState(ctx context.Context) error {
	_, _, _, err := s.loadLatestConfigState(ctx)
	return err
}

// applyInviteMutation writes the config change that updateFn makes to the
// invite list, retrying when another writer advances the config.
func (s *SharedObject) applyInviteMutation(
	ctx context.Context,
	signerPrivKey crypto.PrivKey,
	changeType sobject.SOConfigChangeType,
	updateFn func(invites []*sobject.SOInvite) ([]*sobject.SOInvite, error),
) error {
	// Serialize with local writes and connect a write session.
	return s.host.withConfigWriter(ctx, func() error {
		// Connect the write session while this writer holds the config.
		cli, err := s.getReadyWriteSessionClient(ctx)
		if err != nil {
			return err
		}

		// Write against the latest config, retrying when another writer advances it.
		for attempt := range maxWriteRetries {
			// Read the latest configuration and key epoch for this attempt.
			state, currentCfg, epochs, err := s.loadLatestConfigState(ctx)
			if err != nil {
				return err
			}
			epoch := currentEpochWithFallback(state, epochs)

			// Apply the requested mutation to a copy of the current invites.
			nextInvites, err := updateFn(cloneVTSlice(state.GetInvites()))
			if err != nil {
				return err
			}

			// Sign the invite mutation against the current configuration.
			entry, err := sobject.BuildSOConfigChange(
				s.GetSharedObjectID(),
				currentCfg,
				currentCfg,
				changeType,
				signerPrivKey,
				nil,
			)
			if err != nil {
				return errors.Wrap(err, "build config change")
			}

			// Seal recovery envelopes for the configuration the change publishes.
			recoveryCfg, err := recoveryConfigSnapshot(currentCfg, entry)
			if err != nil {
				return errors.Wrap(err, "build recovery config snapshot")
			}
			recoveryEnvelopes, err := s.buildRecoveryEnvelopesForConfig(
				ctx,
				cli,
				epoch,
				recoveryCfg,
				epoch.GetEpoch(),
			)
			if err != nil {
				return err
			}

			// Publish the invite change and retry only a configuration conflict.
			err = s.host.commitConfigState(ctx, cli, entry, nextInvites, nil, recoveryEnvelopes)
			if err != nil {
				if !isConfigConflict(err) || attempt+1 == maxWriteRetries {
					return err
				}
				continue
			}
			return nil
		}

		// Report exhaustion of the existing conflict retry budget.
		return errors.New("invite mutation failed after max retries due to config conflicts")
	})
}

// CreateSOInviteOp creates a cloud-backed invite and returns the signed invite
// message.
func (s *SharedObject) CreateSOInviteOp(
	ctx context.Context,
	ownerPrivKey crypto.PrivKey,
	providerID string,
	terms *sobject.SOInvite,
) (*sobject.SOInviteMessage, error) {
	msg, invite, err := sobject.BuildSOInviteMessage(s.GetSharedObjectID(), ownerPrivKey, providerID, terms)
	if err != nil {
		return nil, err
	}
	if err := s.CreateInvite(ctx, ownerPrivKey, invite); err != nil {
		return nil, errors.Wrap(err, "store invite on-chain")
	}
	return msg, nil
}

// CreateInvite creates a cloud-backed invite.
func (s *SharedObject) CreateInvite(ctx context.Context, signerPrivKey crypto.PrivKey, invite *sobject.SOInvite) error {
	if invite == nil {
		return errors.New("invite is nil")
	}
	if invite.GetInviteId() == "" {
		return errors.New("invite_id is required")
	}
	if len(invite.GetTokenHash()) == 0 {
		return errors.New("token_hash is required")
	}

	return s.applyInviteMutation(
		ctx,
		signerPrivKey,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE,
		func(invites []*sobject.SOInvite) ([]*sobject.SOInvite, error) {
			for _, existing := range invites {
				if existing.GetInviteId() == invite.GetInviteId() {
					return nil, errors.New("invite_id already exists")
				}
			}
			return append(invites, invite.CloneVT()), nil
		},
	)
}

// RevokeInvite revokes a cloud-backed invite.
func (s *SharedObject) RevokeInvite(ctx context.Context, signerPrivKey crypto.PrivKey, inviteID string) error {
	if inviteID == "" {
		return errors.New("invite_id is required")
	}

	return s.applyInviteMutation(
		ctx,
		signerPrivKey,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE,
		func(invites []*sobject.SOInvite) ([]*sobject.SOInvite, error) {
			for _, invite := range invites {
				if invite.GetInviteId() != inviteID {
					continue
				}
				if invite.GetRevoked() {
					return nil, errors.New("invite is already revoked")
				}
				invite.Revoked = true
				return invites, nil
			}
			return nil, errors.New("invite not found")
		},
	)
}

// IncrementInviteUses increments uses for a cloud-backed invite.
func (s *SharedObject) IncrementInviteUses(ctx context.Context, signerPrivKey crypto.PrivKey, inviteID string) error {
	if inviteID == "" {
		return errors.New("invite_id is required")
	}

	return s.applyInviteMutation(
		ctx,
		signerPrivKey,
		sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES,
		func(invites []*sobject.SOInvite) ([]*sobject.SOInvite, error) {
			for _, invite := range invites {
				if invite.GetInviteId() != inviteID {
					continue
				}
				if err := sobject.ValidateInviteUsable(invite); err != nil {
					return nil, err
				}
				invite.Uses++
				return invites, nil
			}
			return nil, errors.New("invite not found")
		},
	)
}

// RemoveParticipant removes a participant from the shared object.
// Returns true if the participant was found and removed.
func (s *SharedObject) RemoveParticipant(ctx context.Context, targetPeerIDStr string) (bool, error) {
	return s.RemoveParticipantWithRevocation(ctx, targetPeerIDStr, nil)
}

// RemoveParticipantWithRevocation removes a participant from the shared object.
// Returns true if the participant was found and removed.
func (s *SharedObject) RemoveParticipantWithRevocation(
	ctx context.Context,
	targetPeerIDStr string,
	revInfo *sobject.SORevocationInfo,
) (bool, error) {
	if targetPeerIDStr == "" {
		return false, errors.New("target peer id is required")
	}
	removed, err := s.RemoveParticipantsWithRevocation(ctx, []string{targetPeerIDStr}, revInfo)
	return len(removed) != 0, err
}

// RemoveParticipantsWithRevocation removes the target peers from the shared
// object in one signed config change and returns the peers it removed. Peers
// that do not participate are ignored.
func (s *SharedObject) RemoveParticipantsWithRevocation(
	ctx context.Context,
	targetPeerIDs []string,
	revInfo *sobject.SORevocationInfo,
) ([]string, error) {
	var removed []string
	err := s.retryConfigConflicts(ctx, func() error {
		var err error
		removed, err = sobject.RemoveSOParticipants(ctx, s.GetSOHost(), targetPeerIDs, s.privKey, revInfo)
		return err
	})
	return removed, err
}

// retryConfigConflicts runs a configuration write against the latest cloud
// state, retrying when another writer advances the configuration first. The
// cloud reports a conflict with 409. A local head advanced between reading
// the config and locking it fails verification with a head mismatch.
func (s *SharedObject) retryConfigConflicts(ctx context.Context, write func() error) error {
	for attempt := range maxWriteRetries {
		if _, _, _, err := s.loadLatestConfigState(ctx); err != nil {
			return err
		}
		err := write()
		if err == nil || !isConfigConflict(err) || attempt+1 == maxWriteRetries {
			return err
		}
	}
	return nil
}

// SetRosterDropped drops exactly the writers in dropped from the trimming
// roster, signed by the local peer against the latest cloud configuration.
func (s *SharedObject) SetRosterDropped(ctx context.Context, dropped []string) (bool, error) {
	var changed bool
	err := s.retryConfigConflicts(ctx, func() error {
		var err error
		changed, err = sobject.SetSORoster(ctx, s.GetSOHost(), dropped, s.privKey)
		return err
	})
	return changed, err
}

// OrdersConfigChanges returns true: the cloud accepts one change of a config.
func (s *SharedObject) OrdersConfigChanges() bool {
	return true
}

// SetSequencer appoints peerID as the sequencer, or selects Merge when peerID
// is empty, signed by the local peer against the latest cloud configuration.
func (s *SharedObject) SetSequencer(ctx context.Context, peerID string) (bool, error) {
	var changed bool
	err := s.retryConfigConflicts(ctx, func() error {
		var err error
		changed, err = sobject.SetSOSequencer(ctx, s.GetSOHost(), peerID, s.privKey)
		return err
	})
	return changed, err
}

// SetControl changes who controls the shared object, signed or agreed to by
// the local peer against the latest cloud configuration.
func (s *SharedObject) SetControl(ctx context.Context, control sobject.SOControl) error {
	return s.retryConfigConflicts(ctx, func() error {
		return sobject.SetSOControl(ctx, s.GetSOHost(), control, s.privKey)
	})
}

// ApproveConfigChange agrees, as the local peer, to a change another voter
// asked the group for.
func (s *SharedObject) ApproveConfigChange(ctx context.Context, hash []byte) error {
	return sobject.ApproveSOConfigChange(ctx, s.GetSOHost(), hash, s.privKey)
}

// ExecuteQuorumRecovery unlocks the Space's Shamir recovery envelope and
// commits a SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM config change.
func (s *SharedObject) ExecuteQuorumRecovery(
	ctx context.Context,
	shares []string,
	removePeerIDs []string,
	targetControl sobject.SOControl,
) (*sobject.QuorumRecoveryResult, error) {
	var res *sobject.QuorumRecoveryResult
	err := s.retryConfigConflicts(ctx, func() error {
		var rerr error
		res, rerr = sobject.RecoverSOQuorum(ctx, s.GetSOHost(), shares, removePeerIDs, targetControl)
		return rerr
	})
	return res, err
}

// CreateRecoveryShares makes recovery shares for the local peer to save.
func (s *SharedObject) CreateRecoveryShares(ctx context.Context) (*sobject.SOQuorumRecoveryEnvelope, []string, error) {
	return sobject.CreateSORecoveryShares(ctx, s.GetSOHost(), s.privKey)
}

// ConfirmRecoveryShares puts env in use once shares prove the local peer saved
// them, signed or agreed to by the local peer against the latest cloud
// configuration.
func (s *SharedObject) ConfirmRecoveryShares(ctx context.Context, env *sobject.SOQuorumRecoveryEnvelope, shares []string) (bool, error) {
	var accepted bool
	err := s.retryConfigConflicts(ctx, func() error {
		var cerr error
		accepted, cerr = sobject.ConfirmSORecoveryShares(ctx, s.GetSOHost(), env, shares, s.privKey)
		return cerr
	})
	return accepted, err
}

// GetProviderSequencer returns the peer ID Spacewave Cloud signs the shared
// object's order with.
func (s *SharedObject) GetProviderSequencer(ctx context.Context) (string, error) {
	return s.host.getProviderSequencer(ctx, s.tkr.id)
}

// isConfigConflict reports whether a config write lost a race with another
// writer and may be rebuilt against the current head.
func isConfigConflict(err error) bool {
	var ce *cloudError
	if errors.As(err, &ce) && ce.StatusCode == 409 {
		return true
	}
	return errors.Is(err, sobject.ErrConfigChainHeadMismatch)
}

// GetSOHost returns the SOHost for invite operations.
func (s *SharedObject) GetSOHost() *sobject.SOHost {
	return s.host.GetSOHost()
}

// GetPrivKey returns the private key for signing invite messages.
func (s *SharedObject) GetPrivKey() crypto.PrivKey {
	return s.privKey
}

// RotateKeyEpoch issues and posts the key epoch after the held ones on the
// owner's request. It implements sobject.KeyEpochRotator.
func (s *SharedObject) RotateKeyEpoch(ctx context.Context) (*sobject.SOKeyEpoch, error) {
	return s.host.rotateOwnerKeyEpoch(ctx)
}

// GetProviderID returns the provider identifier for the invite message.
func (s *SharedObject) GetProviderID() string {
	return s.tkr.a.GetProviderID()
}

// _ is a type assertion
var (
	_ sobject.SharedObjectHealthAccessor = (*SharedObject)(nil)
	_ sobject.ProviderSequencer          = (*SharedObject)(nil)
	_ sobject.SharedObjectProvider       = (*ProviderAccount)(nil)
	_ sobject.SharedObject               = (*SharedObject)(nil)
	_ sobject.SignedOperationQueuer      = (*SharedObject)(nil)
	_ sobject.InviteHost                 = (*SharedObject)(nil)
	_ sobject.RosterHost                 = (*SharedObject)(nil)
	_ sobject.SequencerHost              = (*SharedObject)(nil)
	_ sobject.ControlHost                = (*SharedObject)(nil)
	_ sobject.QuorumRecoveryHost         = (*SharedObject)(nil)
	_ sobject.KeyEpochRotator            = (*SharedObject)(nil)
)
