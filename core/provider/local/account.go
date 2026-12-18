package provider_local

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	"github.com/s4wave/spacewave/core/bstore"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	provider_gccleanup "github.com/s4wave/spacewave/core/provider/gccleanup"
	"github.com/s4wave/spacewave/core/provider/spacewave/entitykeystore"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/volume"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// providerAccountTracker tracks a ProviderAccount in the world.
type providerAccountTracker struct {
	// p is the provider.
	p *Provider
	// accCtr is the provider account container.
	accCtr *ccontainer.CContainer[*ProviderAccount]
	// accountInfo is the account info to create if absent from the world.
	accountInfo *provider.ProviderAccountInfo
	// generateKey allows the account's volume to generate its peer key when
	// none is stored. It is set only for a new account's first mount, and
	// clears once the volume opens: a reopen of a registered account whose
	// store lost its key refuses rather than start an empty account under a
	// new identity.
	generateKey atomic.Bool
	// refusal holds the error that stopped the volume from opening for good,
	// nil while the account mounts or has mounted.
	refusal *ccontainer.CContainer[error]
}

// ProviderAccount implements the local provider account.
type ProviderAccount struct {
	// t is the tracker.
	t *providerAccountTracker
	// le is the logger.
	le *logrus.Entry
	// vol is the parent volume for storage for the account.
	vol volume.Volume
	// lifecycleCtx ends when the provider account loses its final reference.
	lifecycleCtx context.Context
	// accountSettingsStore shares one AccountSettings mount across callers.
	accountSettingsStore *accountsettings.Store
	// storageManager handles storage backend CRUD, credentials, and placement.
	storageManager *provider_storage.Manager
	// entityKeyStore retains unlocked entity keys across AccountResource mounts.
	entityKeyStore *entitykeystore.EntityKeyStore

	// bstores contains the set of mounted block stores.
	bstores *keyed.KeyedRefCount[string, *bstoreTracker]
	// sobjects contains the set of mounted shared objects.
	sobjects *keyed.KeyedRefCount[string, *sobjectTracker]
	// sessions contains the set of mounted sessions (usually only one).
	sessions *keyed.KeyedRefCount[string, *sessionTracker]

	// mtx guards /changing/ below fields.
	mtx csync.Mutex
	// replicaAuth serializes local account enrollment, checkpoint grants, and revocation.
	replicaAuth csync.Mutex
	// enrolling counts, per shared object id, the enrollments writing its
	// state before they list it. See beginEnrollmentLocked. Guarded by mtx.
	enrolling map[string]int
	// backupsMtx serializes loading the backup registry and changing it.
	backupsMtx csync.Mutex
	// backupsBcast guards backups and wakes backup watches.
	backupsBcast broadcast.Broadcast
	// backups holds each Space backup's actor by ID, nil until the registry
	// loads. Guarded by backupsBcast.
	backups map[string]*spaceBackup
	// soListCtr is the list of shared objects.
	soListCtr *ccontainer.CContainer[*sobject.SharedObjectList]
	// linkedCopiesGen counts the changes of the keep-full-copy setting, so
	// each account replica copy copies its head again under the new one.
	linkedCopiesGen ccontainer.CContainer[uint64]
	// p2pSyncBcast guards p2pSync lifecycle and wakes status watchers.
	p2pSyncBcast broadcast.Broadcast
	// p2pSync holds current P2P sync startup or running state, nil when inactive.
	p2pSync *p2pSyncState
	// p2pSyncCur mirrors p2pSync for block reads that resolve their store
	// without p2pSyncBcast. Set with p2pSync under p2pSyncBcast.
	p2pSyncCur atomic.Pointer[p2pSyncState]
	// p2pNotNeeded records that AutoStartP2PSyncIfNeeded found no paired
	// Device, other Session or shared Space while no P2P sync generation was
	// current, so no peer holds a block this account lacks. Written only
	// under p2pSyncBcast: set by recordP2PSyncNotNeeded and cleared by
	// setP2PSyncLocked when a generation becomes current, so it holds only
	// while p2pSync is nil. Block reads load it without p2pSyncBcast.
	p2pNotNeeded atomic.Bool
	// serveStores holds each mounted block store's reads for a peer's request,
	// keyed by bucket ID: the store without peers, filling nothing. Each value
	// is a *serveStore its block store sets on mount and deletes on exit.
	serveStores rwMap[string, *serveStore]
	// p2pPeerIDs are enrollment peers retained across P2P sync state restarts.
	p2pPeerIDs map[string]peer.ID
	// p2pHeldPeers are the peers each holder, such as one Space's hosting,
	// keeps links to, by holder and then peer ID. A peer's link is released
	// once neither p2pPeerIDs nor any holder lists it. Guarded by
	// p2pSyncBcast.
	p2pHeldPeers map[string]map[string]peer.ID
	// p2pPendingEnrollPeers are device peers recorded by SpaceLink approval that
	// have not joined through their invite yet. The Device dials the owner via
	// the invite, so auto-start must not dial these peers first. Memory-only:
	// after a daemon restart the devices are dialed again for recovery.
	p2pPendingEnrollPeers map[string]struct{}
	// sessionTransport is the running session transport, nil when not active.
	sessionTransport *sessionTransportState
	// transportBcast guards sessionTransport state changes.
	transportBcast broadcast.Broadcast
	// accountSettingsCloudSync mirrors local account settings to a linked cloud
	// account settings SO when a linked cloud account is available.
	accountSettingsCloudSync *routine.StateRoutineContainer[string]
	// linkedCloudAccountDiscovery discovers an existing linked cloud account
	// after the ProviderAccount is published.
	linkedCloudAccountDiscovery *routine.RoutineContainer
	// envelopeRewrapWatcher watches for envelope rewrap work.
	envelopeRewrapWatcher *routine.RoutineContainer
	// placedUploads keeps placed block stores mounted so their writes upload.
	placedUploads *routine.RoutineContainer
	// gcCleanup runs block GC cleanup after foreground delete paths unroot data.
	gcCleanup *routine.RoutineContainer
	// deleteResume finishes, once per start, the shared object deletes a
	// crash left unfinished.
	deleteResume *routine.RoutineContainer
	// gcCleanupRunner serializes provider-account cleanup sweeps.
	gcCleanupRunner *provider_gccleanup.Runner
	// gcCleanupCollect overrides cleanup collection in tests.
	gcCleanupCollect provider_gccleanup.CollectFunc
	// migrationHook runs in tests at each step of a migration import.
	migrationHook func(context.Context, migrationStep) error
	// evictAdmit paces the eviction passes of the placed block stores, or
	// holds nil.
	evictAdmit atomic.Pointer[block_store_writeback.EvictAdmit]
	// uploadAdmit paces the upload rounds of the placed block stores, or
	// holds nil.
	uploadAdmit atomic.Pointer[block_store_writeback.UploadAdmit]
	// resident overrides the resident marks of the placed block stores, as
	// SetResidentMarks sets them.
	resident residentOverride
	// sqlPrimary makes a block store placed on an SQL backend write to that
	// backend and read the local bucket, read only, before it.
	sqlPrimary atomic.Bool
	// rendezvous tracks mounted Space and Account settings keys and publishes
	// atomic rotating-HMAC token snapshots for LAN and nearby discovery.
	rendezvous *rendezvousRegistry
}

// GetVolume returns the parent volume for the account.
func (a *ProviderAccount) GetVolume() volume.Volume {
	return a.vol
}

// GetAccountID returns the provider account identifier.
func (a *ProviderAccount) GetAccountID() string {
	return a.t.accountInfo.GetProviderAccountId()
}

// GetProviderID returns the provider identifier.
func (a *ProviderAccount) GetProviderID() string {
	return a.t.accountInfo.GetProviderId()
}

// GetSharedObjectList returns the current shared object list. The list is
// shared and must not be modified.
func (a *ProviderAccount) GetSharedObjectList() *sobject.SharedObjectList {
	return a.soListCtr.GetValue()
}

// GetSOListCtr returns the shared object list container, for tests that set
// or wait on the list. Production readers use GetSharedObjectList.
func (a *ProviderAccount) GetSOListCtr() *ccontainer.CContainer[*sobject.SharedObjectList] {
	return a.soListCtr
}

// GetStepFactorySet returns the block transform step factory set.
func (a *ProviderAccount) GetStepFactorySet() *block_transform.StepFactorySet {
	return a.t.p.sfs
}

// NewProviderAccountInfo constructs a new provider account info object for the local provider.
func NewProviderAccountInfo(providerID, accountID string) *provider.ProviderAccountInfo {
	return &provider.ProviderAccountInfo{
		ProviderId:            providerID,
		ProviderAccountId:     accountID,
		ProviderFeatures:      getLocalProviderFeatures(),
		ProviderAccountStatus: provider.ProviderAccountStatus_ProviderAccountStatus_READY,
		ProviderAccountState:  nil,
	}
}

// buildProviderAccountTracker builds a new providerAccountTracker for an account id.
func (p *Provider) buildProviderAccountTracker(accountID string) (keyed.Routine, *providerAccountTracker) {
	accCtr := ccontainer.NewCContainer[*ProviderAccount](nil)
	tracker := &providerAccountTracker{
		p:           p,
		accCtr:      accCtr,
		accountInfo: NewProviderAccountInfo(p.info.GetProviderId(), accountID),
		refusal:     ccontainer.NewCContainer[error](nil),
	}
	tracker.generateKey.Store(p.takeCreatingAccount(accountID))
	return tracker.executeProviderAccountTracker, tracker
}

// refuseMount records a volume open that failed for good, so a caller waiting
// for the account gets the error, and returns err. A transient failure is left
// to the tracker's retry.
func (t *providerAccountTracker) refuseMount(ctx context.Context, err error) error {
	if ctx.Err() == nil && volume.IsPermanent(err) {
		t.refusal.SwapValue(func(prev error) error {
			// Keep a refusal the account delete recorded meanwhile.
			if errors.Is(prev, session.ErrAccountDeleting) {
				return prev
			}
			return errors.Wrap(err, "open volume of account "+t.accountInfo.GetProviderAccountId())
		})
	}
	return err
}

// accountVolumeConfig returns the storage volume config of the account.
func (p *Provider) accountVolumeConfig(accountID string) *storage_volume.Config {
	// Select the storage, then name the account's volume in it.
	storageID := p.storageID
	if storageID == "" {
		storageID = "default"
	}
	volumeID := StorageVolumeID(p.info.GetProviderId(), accountID)
	return &storage_volume.Config{
		StorageId:       storageID,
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
	return storage_volume.DeleteVolume(ctx, p.b, p.accountVolumeConfig(accountID))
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
	// Initialize the account tracker context.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()

	// Refuse to open the volume of an account whose delete has started. A
	// reference taken before the mark can rerun this routine after the
	// volume delete; opening the volume then would recreate it. The delete
	// records the refusal before it removes the entries
	// (session.RefuseDeletingTracker), and a run that finds the entries
	// DELETING records it too. The routine then ends without a retry; the
	// next access after the delete finishes takes the refusal and restarts
	// it (session.TakeDeletingRefusal).
	accountID := t.accountInfo.GetProviderAccountId()
	if session.DeletingRefused(t.refusal) {
		return nil
	}
	if err := session.CheckAccountOpenable(ctx, t.p.b, t.p.info.GetProviderId(), accountID); err != nil {
		if errors.Is(err, session.ErrAccountDeleting) {
			t.refusal.SetValue(err)
			return nil
		}
		return err
	}

	// Select the account's volume; only a new account's first mount
	// generates its key.
	volConf := t.p.accountVolumeConfig(t.accountInfo.GetProviderAccountId())
	volConf.VolumeConfig.NoGenerateKey = !t.generateKey.Load()

	// Start the storage volume controller.
	volCtrl, volCtrlRef, err := waitExecVolumeController(
		ctx,
		t.p.b,
		resolver.NewLoadControllerWithConfig(volConf),
		ctxCancel,
	)
	if err != nil {
		return t.refuseMount(ctx, err)
	}
	defer volCtrlRef.Release()

	// Acquire the mounted volume.
	vol, err := volCtrl.GetVolume(ctx)
	if err != nil {
		return t.refuseMount(ctx, err)
	}

	// The volume holds its key now, so a later open must find it stored.
	t.generateKey.Store(false)
	t.refusal.SwapValue(func(err error) error {
		// Keep a refusal the account delete recorded meanwhile.
		if errors.Is(err, session.ErrAccountDeleting) {
			return err
		}
		return nil
	})

	// Construct the ProviderAccount and keyed trackers.
	le := t.p.le.WithField("account-id", t.accountInfo.GetProviderAccountId())
	providerAcc := &ProviderAccount{
		t:            t,
		vol:          vol,
		le:           le,
		lifecycleCtx: ctx,
		rendezvous:   newRendezvousRegistry(),
	}
	providerAcc.accountSettingsStore = accountsettings.NewStore(providerAcc)
	providerAcc.entityKeyStore = entitykeystore.NewEntityKeyStore()
	providerAcc.storageManager = provider_storage.NewManager(
		t.p.b,
		le,
		providerAcc,
		checkStorageLocation,
		providerAcc.releaseStorageBackendStore,
	)

	// Build the block store, shared object and session trackers.
	providerAcc.bstores = keyed.NewKeyedRefCountWithLogger(
		providerAcc.buildBlockStoreTracker,
		t.p.le,
		keyed.WithRetry[string, *bstoreTracker](providerBackoff),
	)
	providerAcc.sobjects = keyed.NewKeyedRefCountWithLogger(
		providerAcc.buildSharedObjectTracker,
		t.p.le,
		keyed.WithRetry[string, *sobjectTracker](providerBackoff),
	)
	providerAcc.sessions = keyed.NewKeyedRefCountWithLogger(
		providerAcc.buildSessionTracker,
		t.p.le,
		keyed.WithRetry[string, *sessionTracker](providerBackoff),
	)

	// Build the cloud settings sync and linked account discovery routines.
	providerAcc.accountSettingsCloudSync = routine.NewStateRoutineContainerWithLogger[string](
		func(v1, v2 string) bool { return v1 == v2 },
		le.WithField("routine", "account-settings-cloud-sync"),
		routine.WithRetry(providerBackoff),
	)
	providerAcc.accountSettingsCloudSync.SetStateRoutine(providerAcc.runAccountSettingsCloudSync)
	providerAcc.linkedCloudAccountDiscovery = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "linked-cloud-account-discovery"),
		routine.WithRetry(providerBackoff),
	)
	providerAcc.linkedCloudAccountDiscovery.SetRoutine(providerAcc.runLinkedCloudAccountDiscovery)

	// Build the envelope rewrap and placed upload routines.
	providerAcc.envelopeRewrapWatcher = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "envelope-rewrap-watcher"),
		routine.WithRetry(providerBackoff),
	)
	providerAcc.envelopeRewrapWatcher.SetRoutine(providerAcc.watchAndRewrapEnvelope)
	providerAcc.placedUploads = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "placed-uploads"),
		routine.WithRetry(providerBackoff),
	)
	providerAcc.placedUploads.SetRoutine(providerAcc.runPlacedUploads)

	// Build the GC cleanup routine.
	providerAcc.gcCleanupRunner = providerAcc.newGCCleanupRunner()
	providerAcc.gcCleanup = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "gc-cleanup-runner"),
		routine.WithRetry(providerBackoff),
	)
	providerAcc.gcCleanup.SetRoutine(providerAcc.runGCCleanup)
	providerAcc.deleteResume = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "sobject-delete-resume"),
		routine.WithRetry(providerBackoff),
	)
	if !deleteStateOff {
		providerAcc.deleteResume.SetRoutine(providerAcc.resumeSharedObjectDeletes)
	}

	// initialize the shared object list and the enrollments in flight
	providerAcc.enrolling = make(map[string]int)
	providerAcc.soListCtr = ccontainer.NewCContainer[*sobject.SharedObjectList](nil)

	// Load the shared object soList
	soList, err := providerAcc.readSharedObjectList(ctx)
	if err != nil {
		return err
	}
	providerAcc.soListCtr.SetValue(soList)

	// Ensure the account settings binding exists.
	if _, err := providerAcc.EnsureAccountSettingsSO(ctx); err != nil {
		return err
	}

	// Start the block stores tracker
	providerAcc.bstores.SetContext(ctx, true)
	defer providerAcc.bstores.ClearContext()

	// Start the shared objects tracker
	providerAcc.sobjects.SetContext(ctx, true)
	defer providerAcc.sobjects.ClearContext()

	// Start the sessions tracker
	providerAcc.sessions.SetContext(ctx, true)
	defer providerAcc.sessions.ClearContext()

	// Cleanup on exit.
	defer providerAcc.StopSessionTransport()
	defer providerAcc.StopP2PSync()

	// Publish the account and wake the Session account waiters, and again
	// once it is withdrawn; not once the account delete refused it.
	if session.DeletingRefused(t.refusal) {
		return nil
	}
	t.accCtr.SetValue(providerAcc)
	t.p.wakeSessionWaiters()
	defer t.p.wakeSessionWaiters()
	defer t.accCtr.SetValue(nil)

	// Start the cloud account discovery and settings sync.
	providerAcc.linkedCloudAccountDiscovery.SetContext(ctx, true)
	defer providerAcc.linkedCloudAccountDiscovery.ClearContext()
	providerAcc.accountSettingsCloudSync.SetContext(ctx, true)
	defer providerAcc.accountSettingsCloudSync.ClearContext()

	// Start the envelope rewrap, placed upload, GC cleanup and delete resume
	// routines.
	providerAcc.envelopeRewrapWatcher.SetContext(ctx, true)
	defer providerAcc.envelopeRewrapWatcher.ClearContext()
	providerAcc.placedUploads.SetContext(ctx, true)
	defer providerAcc.placedUploads.ClearContext()
	providerAcc.gcCleanup.SetContext(ctx, true)
	defer providerAcc.gcCleanup.ClearContext()
	providerAcc.deleteResume.SetContext(ctx, true)
	defer providerAcc.deleteResume.ClearContext()

	// Offer the Volume's collector a prover and fallback walker of its settle front.
	if fp, ok := vol.(volume.FrontProver); ok {
		defer fp.AddFrontProver(providerAcc.openFrontProver)()
	}
	if fw, ok := vol.(volume.FrontWalker); ok {
		defer fw.AddFrontWalker(providerAcc.openFrontWalker)()
	}

	// Run until the account stops.
	<-ctx.Done()
	return context.Canceled
}

// GetProviderAccountFeature returns the implementation of a specific provider feature.
//
// Implements one of SpaceProvider, BlockStoreProvider, ...
// Check GetProviderInfo()=>features in advance before calling this.
// Returns ErrUnimplementedProviderFeature if the feature is not implemented.
func (a *ProviderAccount) GetProviderAccountFeature(ctx context.Context, feature provider.ProviderFeature) (provider.ProviderAccountFeature, error) {
	switch feature {
	case provider.ProviderFeature_ProviderFeature_BLOCK_STORE:
		return bstore.BlockStoreProvider(a), nil
	case provider.ProviderFeature_ProviderFeature_SHARED_OBJECT:
		return sobject.SharedObjectProvider(a), nil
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

// waitExecVolumeController waits for a storage-volume controller without the
// generated typed loader helper so browser builds do not depend on its callback
// select lowering.
func waitExecVolumeController(
	ctx context.Context,
	b bus.Bus,
	dir directive.Directive,
	disposeCb func(),
) (volume.Controller, directive.Reference, error) {
	// Wait for a constructed controller while preserving startup errors.
	execValue, _, ref, err := bus.ExecWaitValue[loader.ExecControllerValue](
		ctx,
		b,
		dir,
		nil,
		disposeCb,
		func(val loader.ExecControllerValue) (bool, error) {
			if err := val.GetError(); err != nil {
				return false, err
			}
			return val.GetController() != nil, nil
		},
	)
	if err != nil {
		return nil, nil, err
	}

	// Keep the typed controller and release an unexpected result.
	volCtrl, ok := execValue.GetController().(volume.Controller)
	if !ok {
		ref.Release()
		return nil, nil, errors.New("exec controller constructed unexpected controller type")
	}
	return volCtrl, ref, nil
}

// _ is a type assertion
var (
	_ provider.ProviderAccount           = (*ProviderAccount)(nil)
	_ provider.StorageStatsProvider      = (*ProviderAccount)(nil)
	_ provider.StorageStatsWatchProvider = (*ProviderAccount)(nil)
)
