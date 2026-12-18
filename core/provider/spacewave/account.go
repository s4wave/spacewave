package provider_spacewave

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/refcount"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	"github.com/s4wave/spacewave/core/bstore"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	provider_gccleanup "github.com/s4wave/spacewave/core/provider/gccleanup"
	"github.com/s4wave/spacewave/core/provider/spacewave/accountstatus"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/billingcache"
	"github.com/s4wave/spacewave/core/provider/spacewave/emailcache"
	spacewave_launcher "github.com/s4wave/spacewave/core/provider/spacewave/launcher"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailboxcache"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailboxrequest"
	"github.com/s4wave/spacewave/core/provider/spacewave/managedbacache"
	"github.com/s4wave/spacewave/core/provider/spacewave/orgstatecache"
	"github.com/s4wave/spacewave/core/provider/spacewave/seedflight"
	"github.com/s4wave/spacewave/core/provider/spacewave/selfenrollmentrun"
	"github.com/s4wave/spacewave/core/provider/spacewave/synctelemetry"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/object"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// providerAccountTracker tracks a ProviderAccount in the world.
type providerAccountTracker struct {
	// p is the provider.
	p *Provider
	// accountID is the account identifier.
	accountID string
	// accCtr is the provider account container.
	accCtr *ccontainer.CContainer[*ProviderAccount]
	// refusal holds session.ErrAccountDeleting once the account's delete
	// started, recorded by the delete or by a run that found it, and nil
	// otherwise. Only an access after the delete finishes clears it.
	refusal *ccontainer.CContainer[error]
}

// ProviderAccount implements the spacewave provider account.
type ProviderAccount struct {
	// le is the logger.
	le *logrus.Entry
	// p is the provider.
	p *Provider
	// accountID is the account identifier on the cloud.
	accountID string
	// vol is the parent volume for storage for the account.
	vol volume.Volume
	// accountSettingsStore shares one AccountSettings mount across callers.
	accountSettingsStore *accountsettings.Store
	// storageManager handles storage backend CRUD, credentials, and placement.
	storageManager *provider_storage.Manager
	// entityCli is the entity client for registration flows.
	entityCli *EntityClient
	// sessionClient is the session client for authenticated API.
	// Guarded by accountBcast after ProviderAccount construction.
	sessionClient *SessionClient
	// sessionClientSessionID is the mounted session that owns sessionClient.
	// Guarded by accountBcast after ProviderAccount construction.
	sessionClientSessionID string
	// sessionSignerGen is the generation of the last signer bound by the slot, guarded by accountBcast.
	sessionSignerGen uint64
	// sessionTransports contains direct transports keyed by mounted Session ID.
	sessionTransports map[string]*sessionTransportState
	// transportComposition selects the direct transport for each Session.
	transportComposition transportCompositionOwner
	// conf is the provider configuration.
	conf *Config
	// sfs is the step factory set for block transforms.
	sfs *block_transform.StepFactorySet
	// objStore is the ObjectStore for account-level persistence (state cache).
	objStore object.ObjectStore

	// wsTracker is the shared session WebSocket tracker.
	wsTracker *wsTracker
	// soLookup holds catalog-miss lookups apart from soListCtr, guarded by accountBcast.
	soLookup sharedObjectLookups
	// soCreated orders created catalog entries against snapshots.
	soCreated createdSharedObjects
	// soListCtr is the persistent shared object list container.
	soListCtr *ccontainer.CContainer[*sobject.SharedObjectList]
	// soListRc coordinates SO list fetches so all callers share one invalidatable path.
	soListRc *refcount.RefCount[struct{}]
	// soListBcast guards the SO list fields below.
	soListBcast broadcast.Broadcast
	// soListAccess indicates subscription status permits SO list access.
	soListAccess bool
	// soListInvalidate restarts soListRc when the cache is stale and returns
	// whether a refetch started.
	soListInvalidate func() bool
	// selfRejoinSweep opportunistically heals missing same-entity SO peers after
	// a new session registers or reconnect invalidates sweep-side caches.
	selfRejoinSweep *routine.StateRoutineContainer[*selfRejoinSweepState]
	// selfEnrollmentRunRoutine schedules explicit visible Session Self-Enrollment runs.
	selfEnrollmentRunRoutine *routine.StateRoutineContainer[*selfenrollmentrun.Request]
	// sessionPresentationReconcile prunes orphaned mirrored session metadata.
	sessionPresentationReconcile *routine.StateRoutineContainer[*sessionPresentationReconcileState]
	// gcCleanup runs block GC cleanup after foreground delete paths unroot data.
	gcCleanup *routine.RoutineContainer
	// gcCleanupRunner serializes provider-account cleanup sweeps.
	gcCleanupRunner *provider_gccleanup.Runner
	// accountFetcherRoutine runs account-state refetches for this account.
	accountFetcherRoutine *routine.RoutineContainer
	// launcherRecheckJobs schedules update_available launcher recheck work.
	launcherRecheckJobs *asyncCallbackJobs
	// presentationJobs mirrors Session presentation metadata off the caller's path.
	presentationJobs *asyncCallbackJobs
	// orgListJobs refetches the loaded organization list after a reconnect.
	orgListJobs *asyncCallbackJobs
	// selfEnrollmentRefresh recomputes the self-enrollment summary off the
	// caller's path, coalescing triggers that arrive during a scan.
	selfEnrollmentRefresh *coalescedTriggerRoutine
	// recoveryKeypairs caches recovery entity keypair listings for every
	// SessionClient of the account.
	recoveryKeypairs recoveryKeypairCache
	// entityKeyStore holds unlocked entity keypairs shared across account
	// resources for this provider account.
	entityKeyStore *EntityKeyStore
	// selfEnrollmentRun tracks visible Session Self-Enrollment progress.
	selfEnrollmentRun *selfEnrollmentRunState
	// managedBAsCache caches the billing accounts created by this caller.
	managedBAsCache *managedbacache.Store
	// p2pSyncs contains direct invite / sync controllers keyed by Session ID.
	p2pSyncs map[string]*p2pSyncState

	// bstores contains the set of mounted block stores.
	bstores *keyed.KeyedRefCount[string, *bstoreTracker]
	// sobjects contains the set of mounted shared objects.
	sobjects *keyed.KeyedRefCount[string, *sobjectTracker]
	// sobjectRuns orders each shared object's tracker runs and cache deletes.
	sobjectRuns cloudRunHandoff
	// sessions contains the set of mounted sessions.
	sessions *keyed.KeyedRefCount[string, *sessionTracker]

	// checkoutWatcher manages the checkout status WebSocket.
	checkoutWatcher *checkoutWatcher

	// accountBcast fires when account state changes.
	// Guards all fields in the accountState struct below.
	accountBcast broadcast.Broadcast
	// transportBcast guards sessionTransports.
	transportBcast broadcast.Broadcast
	// transportReplaceMtx serializes session transport create/replace/stop.
	transportReplaceMtx csync.Mutex
	// p2pSyncMtx guards p2pSyncs.
	p2pSyncMtx sync.Mutex
	// syncTelemetry stores sync activity snapshots keyed by block store id.
	syncTelemetry synctelemetry.Store
	// gcCleanupCollect overrides cleanup collection in tests.
	gcCleanupCollect provider_gccleanup.CollectFunc

	// orgBcast fires when org list changes.
	// Guards orgList, orgListValid, and orgStateCache.
	orgBcast broadcast.Broadcast
	// orgList is the cached org list from the cloud.
	orgList []*api.OrgResponse
	// orgListValid indicates orgList has been fetched at least once.
	orgListValid bool
	// orgStateCache caches full organization detail snapshots keyed by org id.
	orgStateCache *orgstatecache.Store
	// orgSyncs serializes org refresh and reconciliation work keyed by org id.
	orgSyncs *keyed.Keyed[string, struct{}]
	// pendingParticipantSyncs serializes pending participant reconciliation work.
	pendingParticipantSyncs *keyed.Keyed[pendingParticipantSyncKey, struct{}]
	// memberSessionSyncs serializes member session add/remove reconciliation work.
	memberSessionSyncs *keyed.Keyed[memberSessionSyncKey, struct{}]
	// mailboxAutoEntriesMtx guards mailboxAutoEntries.
	mailboxAutoEntriesMtx sync.Mutex
	// mailboxAutoEntries stores pending owner-side mailbox auto-process payloads.
	mailboxAutoEntries map[mailboxAutoProcessKey]*api.MailboxEntry
	// mailboxAutoProcessors serializes owner-side mailbox auto-processing.
	mailboxAutoProcessors *keyed.Keyed[mailboxAutoProcessKey, struct{}]
	// cdnRootChangedMtx guards cdnRootChangedCbs.
	cdnRootChangedMtx sync.Mutex
	// cdnRootChangedCbs fans out cdn-root-changed session WS frames to
	// subscribers. Session resources that mount the anonymous CDN Space
	// register here so they can invalidate their cached root pointer when
	// the cloud publishes a new =root.packedmsg=.
	cdnRootChangedCbs map[*func(spaceID string)]struct{}
	// targetedInvitations caches the targeted invitation inbox.
	targetedInvitations targetedInvitationsCache
	// state holds all cached account state guarded by accountBcast.
	state accountState
}

// RegisterCdnRootChangedCallback subscribes cb to cdn-root-changed session
// WebSocket frames. Returns a release function that unsubscribes. Callers
// MUST release when the subscription is no longer needed. cb is invoked
// from the WS read loop so it should be non-blocking or offload work.
func (a *ProviderAccount) RegisterCdnRootChangedCallback(cb func(spaceID string)) func() {
	// A nil callback has nothing to register.
	if cb == nil {
		return func() {}
	}

	// Register cb under its own address, which the release func removes.
	key := &cb
	a.cdnRootChangedMtx.Lock()
	if a.cdnRootChangedCbs == nil {
		a.cdnRootChangedCbs = make(map[*func(spaceID string)]struct{})
	}
	a.cdnRootChangedCbs[key] = struct{}{}
	a.cdnRootChangedMtx.Unlock()
	return func() {
		a.cdnRootChangedMtx.Lock()
		delete(a.cdnRootChangedCbs, key)
		a.cdnRootChangedMtx.Unlock()
	}
}

// fireCdnRootChanged fans out a cdn-root-changed notification to every
// registered callback. Callbacks are invoked under a snapshot so Register
// and Release calls do not block the WS reader.
func (a *ProviderAccount) fireCdnRootChanged(spaceID string) {
	// Snapshot the callbacks, then call them without the lock.
	var cbs []func(string)
	a.cdnRootChangedMtx.Lock()
	for key := range a.cdnRootChangedCbs {
		cbs = append(cbs, *key)
	}
	a.cdnRootChangedMtx.Unlock()
	for _, cb := range cbs {
		cb(spaceID)
	}
}

// accountState holds all cached account state for a provider account.
// All fields are guarded by ProviderAccount.accountBcast.
type accountState struct {
	// transition is a provider-authenticated redirect for this old attachment.
	transition *provider.AccountTransition
	// info is the cached account state from GET /account/state.
	info *api.AccountStateResponse
	// infoFetching indicates a GET /account/state fetch is in flight.
	infoFetching bool
	// sessions is the cached cloud auth session set from GET /account/state.
	sessions []*api.AccountSessionInfo
	// sessionsValid indicates sessions has been populated at least once.
	sessionsValid bool
	// epoch is the current known epoch (may be ahead of info.Epoch).
	epoch uint64
	// lastFetchedEpoch is the epoch at the time of the last successful fetch.
	lastFetchedEpoch uint64
	// accountBootstrapFetched indicates a live account fetch completed in this
	// provider-account lifecycle. Session registration defers the eager
	// self-rejoin sweep until this flips true so startup does not schedule the
	// same sweep both before and after the initial account bootstrap fetch.
	accountBootstrapFetched bool
	// selfRejoinSweepGeneration increments when a new local session registers or
	// a reconnect invalidates the caches the sweep depends on.
	selfRejoinSweepGeneration uint64
	// selfRejoinSweepRunning indicates the automatic session rejoin sweep is
	// processing readable shared objects.
	selfRejoinSweepRunning bool
	// selfEnrollmentSummary is the cached root-route self-enrollment predicate.
	selfEnrollmentSummary *SelfEnrollmentSummary
	// selfEnrollmentSkippedGenerationKey is the backend skip generation key.
	selfEnrollmentSkippedGenerationKey string
	// selfEnrollmentEntries memoizes the verified config and key epochs of
	// each listed SharedObject by ID, so a summary scan reads the store only
	// for SharedObjects absent here.
	selfEnrollmentEntries map[string]*selfEnrollmentEntry
	// selfEnrollmentEntriesRev increments when a verified cache write or
	// delete invalidates an entry. A scan stores its loads only if the
	// revision is unchanged.
	selfEnrollmentEntriesRev uint64
	// status is the current account status (READY, DORMANT, UNAUTHENTICATED,
	// DELETED).
	status provider.ProviderAccountStatus
	// dormant mirrors the session websocket tracker's idle state: the cloud
	// refused the websocket for access. Only the tracker sets it, and every
	// status derived from a fetched snapshot keeps it.
	dormant bool

	// cachedEmails is the cached email list from GET /account/state.
	cachedEmails []*api.AccountEmailInfo
	// cachedEmailsValid indicates cachedEmails has been populated at least once.
	cachedEmailsValid bool
	// billingCache caches billing account state and usage by billing account id.
	billingCache *billingcache.Store
	// sharedObjectMetadata caches full shared-object metadata by SO ID.
	sharedObjectMetadata map[string]*sharedObjectMetadataState
	// pendingMailboxCache caches owner-visible pending mailbox metadata by SO ID.
	pendingMailboxCache *mailboxcache.Store
	// pendingMailboxSeeds coordinates one mailbox seed fetch per SO ID.
	pendingMailboxSeeds map[string]*seedflight.Seed
	// mailboxRequests tracks invitee-visible cloud invite mailbox decisions.
	mailboxRequests mailboxrequest.Tracker
}

// buildProviderAccountTracker builds a new providerAccountTracker for an account id.
func (p *Provider) buildProviderAccountTracker(accountID string) (keyed.Routine, *providerAccountTracker) {
	accCtr := ccontainer.NewCContainer[*ProviderAccount](nil)
	tracker := &providerAccountTracker{
		p:         p,
		accountID: accountID,
		accCtr:    accCtr,
		refusal:   ccontainer.NewCContainer[error](nil),
	}
	return tracker.executeProviderAccountTracker, tracker
}

// accountVolumeConfig returns the storage volume config of the account.
func accountVolumeConfig(accountID string) *storage_volume.Config {
	volumeID := StorageVolumeID(accountID)
	return &storage_volume.Config{
		StorageId:       "default",
		StorageVolumeId: volumeID,
		VolumeConfig: &volume_controller.Config{
			VolumeIdAlias: []string{volumeID},
		},
	}
}

// DeleteAccountVolume removes the account's volume without opening it, so it
// never creates one; a volume already gone is no error. The volume must not
// be open. A resumed account delete removes the volume through it.
func (p *Provider) DeleteAccountVolume(ctx context.Context, accountID string) error {
	return storage_volume.DeleteVolume(ctx, p.b, accountVolumeConfig(accountID))
}

// RefuseDeletingAccount makes the account's tracker refuse for good, if it
// has a reference, and restarts it (session.RefuseDeletingTracker).
func (p *Provider) RefuseDeletingAccount(accountID string) {
	session.RefuseDeletingTracker(p.accountRc, accountID, func(t *providerAccountTracker) {
		t.refusal.SetValue(session.ErrAccountDeleting)
		t.accCtr.SetValue(nil)
	})
}

// executeProviderAccountTracker executes the provider account tracker routine.
func (t *providerAccountTracker) executeProviderAccountTracker(rctx context.Context) error {
	// Bound the account's routines to this tracker run.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()
	le := t.p.le.WithField("account-id", t.accountID)

	// Refuse to open the volume of an account whose delete has started. A
	// reference taken before the mark can rerun this routine after the
	// volume delete, as the cloud's account deleted event does; opening the
	// volume then would recreate it. The delete records the refusal before
	// it removes the entries (session.RefuseDeletingTracker), and a run that
	// finds the entries DELETING records it too. The routine then ends
	// without a retry; the next access after the delete finishes takes the
	// refusal and restarts it (session.TakeDeletingRefusal).
	if session.DeletingRefused(t.refusal) {
		le.Info("account deleted; not opening its volume")
		return nil
	}
	if err := session.CheckAccountOpenable(ctx, t.p.b, t.p.info.GetProviderId(), t.accountID); err != nil {
		if errors.Is(err, session.ErrAccountDeleting) {
			le.Info("account delete started; not opening its volume")
			t.refusal.SetValue(err)
			return nil
		}
		return err
	}

	// Mount the storage volume for this account.
	volCtrl, _, volCtrlRef, err := loader.WaitExecControllerRunningTyped[volume.Controller](
		ctx,
		t.p.b,
		resolver.NewLoadControllerWithConfig(accountVolumeConfig(t.accountID)),
		ctxCancel,
	)
	if err != nil {
		return err
	}
	defer volCtrlRef.Release()

	// Resolve the mounted storage volume.
	vol, err := volCtrl.GetVolume(ctx)
	if err != nil {
		return err
	}

	// Mount ObjectStore for account-level persistence (state cache).
	objStoreID := AccountStateCacheID(t.accountID)
	objStoreHandle, _, objDiRef, err := volume.ExBuildObjectStoreAPI(
		ctx, t.p.b, false, objStoreID, vol.GetID(), ctxCancel,
	)
	if err != nil {
		return errors.Wrap(err, "mounting account object store")
	}
	defer objDiRef.Release()
	objStore := objStoreHandle.GetObjectStore()

	// Build entity client for registration flows.
	// Use cached entity key if available (set during account creation).
	var entityCli *EntityClient
	entityKeyStore := t.p.GetEntityKeyStore(t.accountID)
	if priv, pid, ok := entityKeyStore.GetAnyUnlockedKey(); ok {
		entityCli = NewEntityClientDirect(
			t.p.httpCli,
			t.p.endpoint,
			t.p.signingEnvPfx,
			priv,
			pid,
		)
	}
	if entityCli == nil {
		entityCli = NewEntityClient(
			t.p.httpCli,
			t.p.endpoint,
			t.p.signingEnvPfx,
			t.p.peer,
		)
	}

	// Construct the account around its clients and storage.
	acc := &ProviderAccount{
		le:             le,
		p:              t.p,
		accountID:      t.accountID,
		vol:            vol,
		objStore:       objStore,
		entityCli:      entityCli,
		conf:           t.p.conf,
		sfs:            t.p.sfs,
		soListCtr:      t.p.getSOListCtr(t.accountID),
		entityKeyStore: entityKeyStore,
	}
	acc.accountSettingsStore = accountsettings.NewStore(acc)
	acc.storageManager = provider_storage.NewManager(
		t.p.b,
		le,
		acc,
		nil,
		acc.releaseStorageBackendStore,
	)

	// Wire the session client, Self-Enrollment state and SharedObject list.
	acc.selfEnrollmentRun = newSelfEnrollmentRunState(acc)
	acc.soListCtr.SetValue(nil)
	acc.soListRc = refcount.NewRefCount(nil, true, nil, nil, acc.resolveSharedObjectList)

	// Build the self-rejoin sweep, primed from the unlocked entity keys.
	acc.selfRejoinSweep = routine.NewStateRoutineContainerWithLogger(
		equalSelfRejoinSweepState,
		le.WithField("component", "self-rejoin-sweep"),
		routine.WithRetry(providerBackoff),
	)
	acc.selfRejoinSweep.SetStateRoutine(acc.runSelfRejoinSweep)
	acc.primeSelfRejoinSweepFromUnlockedEntityKeys()

	// Build the explicit Self-Enrollment run and presentation reconcile routines.
	acc.selfEnrollmentRunRoutine = routine.NewStateRoutineContainerWithLogger[*selfenrollmentrun.Request](
		nil,
		le.WithField("component", "self-enrollment-run"),
	)
	acc.selfEnrollmentRunRoutine.SetStateRoutine(acc.selfEnrollmentRun.run)
	acc.sessionPresentationReconcile = routine.NewStateRoutineContainerWithLogger(
		equalSessionPresentationReconcileState,
		le.WithField("component", "session-presentation-reconcile"),
		routine.WithRetry(providerBackoff),
	)
	acc.sessionPresentationReconcile.SetStateRoutine(acc.runSessionPresentationReconcile)

	// Build the garbage collection cleanup routine.
	acc.gcCleanupRunner = provider_gccleanup.NewRunner(
		le.WithField("component", "gc-cleanup-runner"),
		"GC swept nodes after provider account cleanup",
		acc.collectGCRootlessBlocks,
	)
	acc.gcCleanup = routine.NewRoutineContainerWithLogger(
		le.WithField("component", "gc-cleanup-runner"),
		routine.WithRetry(providerBackoff),
	)
	acc.gcCleanup.SetRoutine(acc.gcCleanupRunner.Run)

	// Build the account fetcher and organization processor routines.
	acc.accountFetcherRoutine = routine.NewRoutineContainerWithLogger(
		le.WithField("component", "account-fetcher"),
		routine.WithExitCb(func(err error) {
			if err != nil && !errors.Is(err, context.Canceled) {
				le.WithError(err).Warn("account fetcher exited")
			}
		}),
	)
	acc.accountFetcherRoutine.SetRoutine(acc.accountFetcher)

	// Build the launcher recheck and presentation jobs.
	acc.launcherRecheckJobs = newAsyncCallbackJobs(func(jobCtx context.Context) {
		if err := spacewave_launcher.ExRecheckDistConfig(jobCtx, t.p.b, ""); err != nil && !errors.Is(err, context.Canceled) {
			le.WithError(err).Warn("launcher recheck failed")
		}
	})
	acc.presentationJobs = newAsyncCallbackJobs(nil)
	acc.orgListJobs = newAsyncCallbackJobs(acc.refreshOrganizationState)
	acc.selfEnrollmentRefresh = newCoalescedTriggerRoutine(le, "self-enrollment-refresh", acc.refreshSelfEnrollmentSummary)

	// Refetch account state when a checkout completes.
	acc.checkoutWatcher = newCheckoutWatcher(
		le.WithField("component", "checkout-watcher"),
		acc.currentSessionClient,
		func() {
			// Checkout completed: bump epoch to trigger a fresh fetch of the
			// updated subscription status from the cloud.
			acc.BumpLocalEpoch()
		},
	)

	// Track the Session websocket and apply its events to the account.
	acc.wsTracker = newWSTracker(
		le.WithField("component", "session-tracker"),
		acc.currentSessionClient,
		&acc.accountBcast,
		accountWSEvents{acc: acc, ctx: ctx},
	)

	// Build the block store and organization sync managers.
	acc.bstores = keyed.NewKeyedRefCountWithLogger(
		acc.buildBlockStoreTracker,
		le,
		keyed.WithRetry[string, *bstoreTracker](providerBackoff),
	)
	acc.orgSyncs = keyed.NewKeyedWithLogger(
		acc.buildOrgSyncRoutine,
		le.WithField("subsystem", "org-sync"),
		keyed.WithRetry[string, struct{}](providerBackoff),
	)

	// Build the pending participant and member Session sync managers.
	var pendingParticipantSyncs *keyed.Keyed[pendingParticipantSyncKey, struct{}]
	pendingParticipantSyncs = keyed.NewKeyedWithLogger(
		acc.buildPendingParticipantSyncRoutine,
		le.WithField("subsystem", "pending-participants"),
		keyed.WithRetry[pendingParticipantSyncKey, struct{}](providerBackoff),
		keyed.WithExitCb(func(key pendingParticipantSyncKey, _ keyed.Routine, _ struct{}, err error) {
			if err == nil {
				pendingParticipantSyncs.RemoveKey(key)
			}
		}),
	)
	acc.pendingParticipantSyncs = pendingParticipantSyncs
	var memberSessionSyncs *keyed.Keyed[memberSessionSyncKey, struct{}]
	memberSessionSyncs = keyed.NewKeyedWithLogger(
		acc.buildMemberSessionSyncRoutine,
		le.WithField("subsystem", "member-sessions"),
		keyed.WithRetry[memberSessionSyncKey, struct{}](providerBackoff),
		keyed.WithExitCb(func(key memberSessionSyncKey, _ keyed.Routine, _ struct{}, err error) {
			if err == nil {
				memberSessionSyncs.RemoveKey(key)
			}
		}),
	)
	acc.memberSessionSyncs = memberSessionSyncs

	// Build the SharedObject and mailbox auto-processing managers.
	acc.sobjects = keyed.NewKeyedRefCountWithLogger(
		acc.buildSharedObjectTracker,
		le,
		keyed.WithRetry[string, *sobjectTracker](providerBackoff),
	)
	var mailboxAutoProcessors *keyed.Keyed[mailboxAutoProcessKey, struct{}]
	mailboxAutoProcessors = keyed.NewKeyedWithLogger(
		acc.buildMailboxAutoProcessRoutine,
		le.WithField("subsystem", "mailbox-auto-process"),
		keyed.WithRetry[mailboxAutoProcessKey, struct{}](providerBackoff),
		keyed.WithExitCb(func(key mailboxAutoProcessKey, _ keyed.Routine, _ struct{}, err error) {
			if err == nil {
				acc.clearMailboxAutoProcessEntry(key)
				mailboxAutoProcessors.RemoveKey(key)
			}
		}),
	)
	acc.mailboxAutoProcessors = mailboxAutoProcessors

	// Build the Session tracker manager.
	acc.sessions = keyed.NewKeyedRefCountWithLogger(
		acc.buildSessionTracker,
		le,
		keyed.WithRetry[string, *sessionTracker](providerBackoff),
	)

	// Start the block store trackers.
	acc.bstores.SetContext(ctx, true)
	defer acc.bstores.ClearContext()

	// Start the organization syncs.
	acc.orgSyncs.SetContext(ctx, true)
	defer acc.orgSyncs.ClearContext()

	// Start the pending participant syncs.
	acc.pendingParticipantSyncs.SetContext(ctx, true)
	defer acc.pendingParticipantSyncs.ClearContext()

	// Start the member Session syncs.
	acc.memberSessionSyncs.SetContext(ctx, true)
	defer acc.memberSessionSyncs.ClearContext()

	// Start the SharedObject trackers.
	acc.sobjects.SetContext(ctx, true)
	defer acc.sobjects.ClearContext()

	// Start mailbox auto-processing.
	acc.mailboxAutoProcessors.SetContext(ctx, true)
	defer acc.mailboxAutoProcessors.ClearContext()

	// Start the Session trackers.
	acc.sessions.SetContext(ctx, true)
	defer acc.sessions.ClearContext()

	// Start the checkout watcher.
	acc.checkoutWatcher.SetContext(ctx)
	defer acc.checkoutWatcher.ClearContext()

	// Start the launcher recheck, presentation, organization list and
	// self-enrollment refresh jobs.
	acc.launcherRecheckJobs.SetContext(ctx)
	defer acc.launcherRecheckJobs.ClearContext()
	acc.presentationJobs.SetContext(ctx)
	defer acc.presentationJobs.ClearContext()
	acc.orgListJobs.SetContext(ctx)
	defer acc.orgListJobs.ClearContext()
	acc.selfEnrollmentRefresh.SetContext(ctx)
	defer acc.selfEnrollmentRefresh.ClearContext()

	// Start the Session websocket and hold it for the account.
	acc.wsTracker.SetContext(ctx)
	defer acc.wsTracker.ClearContext()
	wsTrackerRef := acc.wsTracker.AddRef()
	defer wsTrackerRef.Release()

	// Seed the SharedObject list from the store and store each later list.
	storedSOList := acc.seedSharedObjectList(ctx)
	soListPersist := routine.NewRoutineContainerWithLogger(
		le.WithField("component", "so-list-persist"),
		routine.WithRetry(providerBackoff),
	)
	soListPersist.SetRoutine(func(ctx context.Context) error {
		return acc.persistSharedObjectList(ctx, storedSOList)
	})
	soListPersist.SetContext(ctx, true)
	defer soListPersist.ClearContext()

	// Start the SharedObject list routine.
	_ = acc.soListRc.SetContext(ctx)
	defer acc.soListRc.ClearContext()

	// Start the self-rejoin sweep.
	acc.selfRejoinSweep.SetContext(ctx, true)
	defer acc.selfRejoinSweep.ClearContext()

	// Start explicit Self-Enrollment runs.
	acc.selfEnrollmentRunRoutine.SetContext(ctx, true)
	defer acc.selfEnrollmentRunRoutine.ClearContext()

	// Start pruning orphaned Session presentation metadata.
	acc.sessionPresentationReconcile.SetContext(ctx, true)
	defer acc.sessionPresentationReconcile.ClearContext()

	// Start garbage collection cleanup.
	acc.gcCleanup.SetContext(ctx, true)
	defer acc.gcCleanup.ClearContext()

	// Start the account state fetcher.
	acc.accountFetcherRoutine.SetContext(ctx, false)
	defer acc.accountFetcherRoutine.ClearContext()

	// Load cached account state from ObjectStore for instant bootstrap.
	if cached, err := acc.loadAccountStateCache(ctx); err != nil {
		le.WithError(err).Warn("failed to load account state cache")
	} else if cached != nil && cached.GetState().SizeVT() != 0 {
		state := cached.GetState()
		var reconcileState *sessionPresentationReconcileState
		acc.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			// Install the cached state and announce it.
			acc.state.info = state
			acc.state.status = accountstatus.Loaded(state, acc.state.dormant)
			acc.state.lastFetchedEpoch = uint64(cached.GetFetchedEpoch())
			reconcileState = acc.buildSessionPresentationReconcileStateLocked()
			broadcast()
		})
		acc.setSessionPresentationReconcileState(reconcileState)
		le.WithField("epoch", cached.GetFetchedEpoch()).Debug("loaded cached account state")
		acc.syncSharedObjectListAccess(state.GetSubscriptionStatus())
	}

	// Bump epoch to trigger the initial account state fetch.
	acc.BumpLocalEpoch()

	// Startup complete; publish the account, unless its delete refused it.
	if session.DeletingRefused(t.refusal) {
		return nil
	}
	t.accCtr.SetValue(acc)
	defer t.accCtr.SetValue(nil)

	// Offer the Volume's collector a prover and fallback walker of its settle front.
	if fp, ok := vol.(volume.FrontProver); ok {
		defer fp.AddFrontProver(acc.openFrontProver)()
	}
	if fw, ok := vol.(volume.FrontWalker); ok {
		defer fw.AddFrontWalker(acc.openFrontWalker)()
	}

	// Hold the account until its lifetime ends.
	<-ctx.Done()
	return context.Canceled
}

// ReplaceEntityClient replaces the entity client used for registration flows.
func (a *ProviderAccount) ReplaceEntityClient(cli *EntityClient) {
	if cli == nil {
		return
	}
	a.entityCli = cli
}

// GetVolume returns the parent volume for the account.
func (a *ProviderAccount) GetVolume() volume.Volume {
	return a.vol
}

// GetStepFactorySet returns the block transform step factory set.
func (a *ProviderAccount) GetStepFactorySet() *block_transform.StepFactorySet {
	return a.sfs
}

// GetAccountID returns the account identifier.
func (a *ProviderAccount) GetAccountID() string {
	return a.accountID
}

// GetProviderID returns the provider identifier.
func (a *ProviderAccount) GetProviderID() string {
	return a.p.info.GetProviderId()
}

// GetLogger returns the logger for this account.
func (a *ProviderAccount) GetLogger() *logrus.Entry {
	return a.le
}

// ReadAccountState runs read, when not nil, while the account state is
// locked, and returns a channel that closes at the next account state change.
// The snapshot getters that need the account lock are called inside read; read
// must not call ReadAccountState or a method that takes the lock.
func (a *ProviderAccount) ReadAccountState(read func()) <-chan struct{} {
	var ch <-chan struct{}
	a.accountBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
		if read != nil {
			read()
		}
	})
	return ch
}

// ReadOrgState runs read, when not nil, while the organization cache is
// locked, and returns a channel that closes at the next organization cache
// change. read must not call a method that takes the organization lock.
func (a *ProviderAccount) ReadOrgState(read func()) <-chan struct{} {
	var ch <-chan struct{}
	a.orgBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
		if read != nil {
			read()
		}
	})
	return ch
}

// GetCachedOrganization returns the cached org summary when available.
func (a *ProviderAccount) GetCachedOrganization(orgID string) *api.OrgResponse {
	if orgID == "" {
		return nil
	}

	var org *api.OrgResponse
	a.orgBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if !a.orgListValid {
			return
		}
		for _, candidate := range a.orgList {
			if candidate.GetId() != orgID {
				continue
			}
			org = candidate.CloneVT()
			return
		}
	})
	return org
}

// GetAccountStatus returns the current account status.
// Call it inside ReadAccountState, or the result may be stale.
func (a *ProviderAccount) GetAccountStatus() provider.ProviderAccountStatus {
	return a.state.status
}

// SetAccountStatus sets the account status and broadcasts the change.
func (a *ProviderAccount) SetAccountStatus(status provider.ProviderAccountStatus) {
	var rejoinState *selfRejoinSweepState
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.state.status = status
		rejoinState = a.buildSelfRejoinSweepStateLocked()
		broadcast()
	})
	a.setSelfRejoinSweepState(rejoinState)
}

// setEpoch sets the epoch to max(current, n) and broadcasts if changed.
// Called by wsTracker when an account_changed event arrives with an epoch.
func (a *ProviderAccount) setEpoch(n uint64) {
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if n > a.state.epoch {
			a.state.epoch = n
			a.getBillingCacheLocked().Invalidate("")
			a.getManagedBAsCacheLocked().Invalidate()
			broadcast()
		}
	})
}

// BumpLocalEpoch increments the local epoch by 1 and broadcasts.
// Called by RPC handlers after a successful mutation to trigger a fetch.
func (a *ProviderAccount) BumpLocalEpoch() {
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.state.epoch++
		a.getBillingCacheLocked().Invalidate("")
		a.getManagedBAsCacheLocked().Invalidate()
		broadcast()
	})
}

// SetCachedPrimaryEmail updates the cached email snapshot immediately after a
// successful primary-email mutation so WatchEmails subscribers see the change
// without waiting for the next cloud fetch cycle.
func (a *ProviderAccount) SetCachedPrimaryEmail(email string) {
	if email == "" {
		return
	}
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Only a loaded email list can be updated.
		if !a.state.cachedEmailsValid || len(a.state.cachedEmails) == 0 {
			return
		}

		// Store the list with email as primary and wake on a change.
		next, changed := emailcache.SetPrimaryEmail(a.state.cachedEmails, email)
		if !changed {
			return
		}
		a.state.cachedEmails = next
		broadcast()
	})
}

// KeypairsSnapshot returns the cached keypairs slice.
// Call it inside ReadAccountState.
func (a *ProviderAccount) KeypairsSnapshot() []*session.EntityKeypair {
	if a.state.info == nil {
		return nil
	}
	return a.state.info.GetKeypairs()
}

// AuthMethodsSnapshot returns the cached auth-method rows.
// Call it inside ReadAccountState.
func (a *ProviderAccount) AuthMethodsSnapshot() []*api.AccountAuthMethod {
	if a.state.info == nil {
		return nil
	}
	return a.state.info.GetAuthMethods()
}

// AccountStateSnapshot returns the full cached account state.
// Call it inside ReadAccountState.
func (a *ProviderAccount) AccountStateSnapshot() *api.AccountStateResponse {
	return a.state.info
}

// SessionsSnapshot returns the cached cloud auth session set.
// Call it inside ReadAccountState.
func (a *ProviderAccount) SessionsSnapshot() ([]*api.AccountSessionInfo, bool) {
	return a.state.sessions, a.state.sessionsValid
}

// GetCurrentSessionPeerID returns the mounted session peer ID used for the
// account signer when available.
func (a *ProviderAccount) GetCurrentSessionPeerID() peer.ID {
	cli, err := a.GetSessionClient()
	if err != nil {
		return ""
	}
	return cli.GetPeerID()
}

// EmailsSnapshot returns the cached email list.
// Call it inside ReadAccountState.
func (a *ProviderAccount) EmailsSnapshot() ([]*api.AccountEmailInfo, bool) {
	return a.state.cachedEmails, a.state.cachedEmailsValid
}

// GetSubscriptionStatus returns the normalized subscription status string from
// account state. Fetches GET /account/state on cache miss. Returns "" if not
// yet determined.
func (a *ProviderAccount) GetSubscriptionStatus(ctx context.Context) (string, error) {
	state, err := a.GetAccountState(ctx)
	if err != nil {
		return "", err
	}
	return state.GetSubscriptionStatus().NormalizedString(), nil
}

// getUsername returns the account's username from the cached account state.
func (a *ProviderAccount) getUsername(ctx context.Context) (string, error) {
	state, err := a.GetAccountState(ctx)
	if err != nil {
		return "", errors.Wrap(err, "get account state")
	}
	return state.GetEntityId(), nil
}

// GetAccountState returns cached account state, fetching GET /account/state on
// cache miss. Uses a fetching flag to coalesce concurrent callers so only one
// HTTP request is made. Other goroutines wait on the broadcast for the result.
func (a *ProviderAccount) GetAccountState(ctx context.Context) (*api.AccountStateResponse, error) {
	for {
		var info *api.AccountStateResponse
		var ch <-chan struct{}
		var shouldFetch bool
		var cli *SessionClient
		a.accountBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			info = a.state.info
			cli = a.sessionClient
			if info == nil && !a.state.infoFetching &&
				cli.GetSessionSigner().CanSign() && cli.GetPeerID() != "" {
				a.state.infoFetching = true
				shouldFetch = true
			}
			ch = getWaitCh()
		})
		if info != nil {
			return info, nil
		}
		if shouldFetch {
			// Retain the generation used by this fetch across replacement.
			generation := cli.GetSessionSigner().GetGeneration()
			fetched, err := cli.GetAccountState(ctx)
			if err == nil && a.observeAccountTransition(fetched.GetTransition(), fetched.GetAccountId(), cli.GetPeerID().String()) {
				err = errAccountTransitionPending
			}
			if err != nil {
				// End the fetch, and retry at once when the session client
				// was replaced by one that can sign.
				var (
					waitCh       <-chan struct{}
					retryOnEvent bool
				)
				a.accountBcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
					// Wake waiters on the ended fetch.
					a.state.infoFetching = false
					broadcast()
					waitCh = getWaitCh()

					// Check whether a newer client can sign.
					current := a.sessionClient
					signer := current.GetSessionSigner()
					retryOnEvent = signer.GetGeneration() > generation && signer.CanSign() && signer.GetPeerID() != ""
				})
				if errors.Is(err, ErrSigningUnavailable) {
					if retryOnEvent {
						continue
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-waitCh:
						continue
					}
				}
				return nil, err
			}
			a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				a.state.info = fetched
				a.state.status = accountstatus.Loaded(fetched, a.state.dormant)
				a.state.infoFetching = false
				broadcast()
			})
			a.syncSharedObjectListAccess(fetched.GetSubscriptionStatus())
			a.refreshSelfRejoinSweepState()
			return fetched, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

// DeleteAccount sends a signed account deletion request to the cloud.
// entityKeys and entityPeerIDs are the multi-sig entity keys for the account.
func (a *ProviderAccount) DeleteAccount(
	ctx context.Context,
	entityKeys []crypto.PrivKey,
	entityPeerIDs []string,
) error {
	_, err := a.entityCli.DeleteAccount(ctx, a.accountID, entityKeys, entityPeerIDs)
	return err
}

// GetProviderAccountFeature returns the implementation of a specific provider feature.
func (a *ProviderAccount) GetProviderAccountFeature(ctx context.Context, feature provider.ProviderFeature) (provider.ProviderAccountFeature, error) {
	switch feature {
	case provider.ProviderFeature_ProviderFeature_BLOCK_STORE:
		return bstore.BlockStoreProvider(a), nil
	case provider.ProviderFeature_ProviderFeature_SHARED_OBJECT:
		return sobject.SharedObjectProvider(a), nil
	case provider.ProviderFeature_ProviderFeature_SHARED_OBJECT_RECOVERY:
		return sobject.SharedObjectRecoveryProvider(a), nil
	case provider.ProviderFeature_ProviderFeature_SESSION:
		return session.SessionProvider(a), nil
	default:
		return nil, provider.ErrUnimplementedProviderFeature
	}
}

// GetStorageStats returns storage usage statistics for the account volume.
func (a *ProviderAccount) GetStorageStats(ctx context.Context) (*volume.StorageStats, error) {
	return a.vol.GetStorageStats(ctx)
}

// GetStorageStatsSnapshotWithWait returns current storage statistics and a
// change channel for storage stats updates.
func (a *ProviderAccount) GetStorageStatsSnapshotWithWait(
	ctx context.Context,
) (*volume.StorageStats, <-chan struct{}, error) {
	statsProvider, ok := a.vol.(provider.StorageStatsWatchProvider)
	if !ok {
		stats, err := a.GetStorageStats(ctx)
		return stats, nil, err
	}
	return statsProvider.GetStorageStatsSnapshotWithWait(ctx)
}

// _ is a type assertion
var (
	_ provider.ProviderAccount           = (*ProviderAccount)(nil)
	_ provider.StorageStatsProvider      = (*ProviderAccount)(nil)
	_ provider.StorageStatsWatchProvider = (*ProviderAccount)(nil)
)
