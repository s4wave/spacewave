package provider_spacewave

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/bstore"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_controller "github.com/s4wave/spacewave/db/block/store/controller"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/object"
	"github.com/sirupsen/logrus"
)

// errPlacementChanged cancels the current block-store mount so keyed.KeyedRefCount
// immediately remounts the tracker with its updated StorageBackend placement.
var errPlacementChanged = errors.New("storage backend placement changed")

// GetUploadStatus returns the active BYO storage backend and upload status,
// along with a channel that closes when status changes.
func (b *BlockStore) GetUploadStatus() (provider_storage.UploadStatus, <-chan struct{}) {
	if b.wb == nil {
		return provider_storage.UploadStatus{Backend: b.byoBackend}, nil
	}
	status, changed := b.wb.GetStatus()
	return provider_storage.UploadStatus{
		Backend: b.byoBackend,
		Status:  status,
	}, changed
}

// watchUploadStatus streams upload status across block-store handle remounts.
func (t *bstoreTracker) watchUploadStatus(
	ctx context.Context,
	fn func(provider_storage.UploadStatus) error,
) error {
	for {
		// Wait for the tracker to publish an active BlockStore handle.
		bs, err := t.bstoreCtr.WaitValue(ctx, nil)
		if err != nil {
			return err
		}

		// Follow that handle until the tracker replaces or withdraws it.
		handleCtx, handleCancel := context.WithCancel(ctx)
		go func() {
			_, _ = t.bstoreCtr.WaitValueChange(handleCtx, bs, nil)
			handleCancel()
		}()
		err = watchCloudHandleUploadStatus(handleCtx, bs, fn)
		handleCancel()
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
}

// watchCloudHandleUploadStatus streams upload status for one mounted BlockStore.
func watchCloudHandleUploadStatus(
	ctx context.Context,
	bs *BlockStore,
	fn func(provider_storage.UploadStatus) error,
) error {
	for {
		status, changed := bs.GetUploadStatus()
		if err := fn(status); err != nil {
			return err
		}
		if changed == nil {
			<-ctx.Done()
			return context.Canceled
		}
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-changed:
		}
	}
}

// isAccountSettingsBlockStore reports whether this tracker backs the account's
// own AccountSettings SharedObject, which must never recurse into settings.
func (t *bstoreTracker) isAccountSettingsBlockStore() bool {
	if t.a == nil {
		return false
	}
	ref := t.a.getAccountSettingsBindingRefSnapshot()
	if ref == nil {
		return false
	}
	return ref.GetBlockStoreId() == t.id
}

// resolvePlacement reads the current BlockStorePlacement and StorageBackend
// for this tracker, returning nils when unplaced or when AccountSettings is
// not yet bound.
func (t *bstoreTracker) resolvePlacement(
	ctx context.Context,
) (*account_settings.BlockStorePlacement, *account_settings.StorageBackend) {
	// Skip placement lookup for AccountSettings itself or bare test accounts.
	if t.a == nil || t.a.accountSettingsStore == nil || t.isAccountSettingsBlockStore() {
		return nil, nil
	}
	if t.a.getAccountSettingsBindingRefSnapshot() == nil {
		return nil, nil
	}

	// Read the current AccountSettings snapshot and find this store's placement.
	settings, _, err := t.a.accountSettingsStore.Read(ctx)
	if err != nil {
		if !errors.Is(err, sobject.ErrSharedObjectNotFound) && ctx.Err() == nil {
			t.a.le.WithError(err).WithField("bstore-id", t.id).Debug("unable to read account settings for placement")
		}
		return nil, nil
	}
	placement := settings.FindBlockStorePlacement(t.id)
	if placement == nil {
		return nil, nil
	}
	backend := settings.FindStorageBackend(placement.GetStorageBackendId())
	if backend == nil {
		return nil, nil
	}
	return placement, backend
}

// watchPlacementChange watches AccountSettings in the background and returns a
// channel that closes when this block store's placement backend ID changes.
func (t *bstoreTracker) watchPlacementChange(
	ctx context.Context,
	currentBackendID string,
) <-chan struct{} {
	// Return a never-closing channel when AccountSettings is unavailable.
	changed := make(chan struct{})
	if t.a == nil || t.a.accountSettingsStore == nil || t.isAccountSettingsBlockStore() {
		return changed
	}
	if t.a.getAccountSettingsBindingRefSnapshot() == nil {
		return changed
	}

	// Watch the shared AccountSettings broadcast for placement changes.
	go func() {
		_ = t.a.accountSettingsStore.Watch(ctx, func(settings *account_settings.AccountSettings, _ uint64) error {
			nextID := settings.FindBlockStorePlacement(t.id).GetStorageBackendId()
			if nextID != currentBackendID {
				close(changed)
				return errPlacementChanged
			}
			return nil
		})
	}()
	return changed
}

// executePlacedBlockStore mounts this cloud Space's block store against a
// user-configured StorageBackend (S3 or SQL) using writeback over upper.
func (t *bstoreTracker) executePlacedBlockStore(
	ctx context.Context,
	le *logrus.Entry,
	objStore object.ObjectStore,
	upper block.StoreOps,
	decodedBlocks *block.DecodedBlockCache,
	backend *account_settings.StorageBackend,
) error {
	// Open the configured S3 or SQL backend store with decrypted credentials.
	remoteStore, err := t.openBYOBackendStore(ctx, le, objStore, backend)
	if err != nil {
		return errors.Wrap(err, "opening storage backend")
	}
	defer remoteStore.Close()

	// Wrap the local cache bucket with writeback targeting the user's backend.
	wbStore := kvtx_prefixer.NewPrefixer(objStore, []byte("byo-writeback/"))
	wb, err := block_store_writeback.NewStore(ctx, upper, upper, wbStore, "byo-writeback", true)
	if err != nil {
		return errors.Wrap(err, "creating byo writeback store")
	}
	wbCtx, wbCancel := context.WithCancel(ctx)
	defer wbCancel()
	go func() {
		if runErr := wb.Upload(wbCtx, remoteStore); wbCtx.Err() == nil {
			le.WithError(runErr).Warn("byo storage backend writeback stopped")
		}
	}()

	// Build and register the BlockStore controller backed by the writeback store.
	localID := BlockStoreID(t.a.accountID, t.id)
	bstoreHandle := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{
			Store:         block_store.NewStore(localID, wb),
			DecodedBlocks: decodedBlocks,
		},
		forceSync:  func(syncCtx context.Context) error { return waitWritebackFlushed(syncCtx, wb) },
		cacheStore: upper,
		peerFills:  wb,
		cloudStore: remoteStore,
		wb:         wb,
		byoBackend: backend.CloneVT(),
		holds:      newLeasedHolds(),
	}
	bstoreCtrl := block_store_controller.NewController(
		le,
		controller.NewInfo(ControllerID+"/bstore", Version, "byo block store for: "+localID),
		block_store_controller.NewBlockStoreBuilder(bstoreHandle),
		[]string{localID},
		true,
		[]string{localID},
		false,
		false,
	)
	relBstoreCtrl, err := t.a.p.b.AddController(ctx, bstoreCtrl, nil)
	if err != nil {
		return errors.Wrap(err, "adding byo bstore controller")
	}
	defer relBstoreCtrl()

	// Publish the handle and remount if the AccountSettings placement changes.
	le.WithField("storage-backend-id", backend.GetId()).Debug("mounted cloud bstore on user storage backend")
	t.bstoreCtr.SetValue(bstoreHandle)
	placementChanged := t.watchPlacementChange(ctx, backend.GetId())
	select {
	case <-ctx.Done():
		t.bstoreCtr.SetValue(nil)
		return context.Canceled
	case <-placementChanged:
		t.bstoreCtr.SetValue(nil)
		return errPlacementChanged
	}
}

// waitWritebackFlushed waits until wb has uploaded all pending blocks or reports an error.
func waitWritebackFlushed(ctx context.Context, wb *block_store_writeback.Store) error {
	for {
		status, changed := wb.GetStatus()
		if status.Err != nil {
			return status.Err
		}
		if status.Pending == 0 {
			return nil
		}
		// Only held blocks remain: they keep their markers until repaired, so
		// the flush cannot finish.
		if status.Held != nil && status.Pending <= status.Held.Count {
			return status.Held
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// UploadedBefore reports whether the BYO writeback store has uploaded every
// block written before at.
func (b *BlockStore) UploadedBefore(ctx context.Context, at time.Time) (bool, error) {
	if b.wb == nil {
		return false, nil
	}
	return b.wb.UploadedBefore(ctx, at)
}

// openBYOBackendStore opens the S3 or SQL BackendStore for backend.
func (t *bstoreTracker) openBYOBackendStore(
	ctx context.Context,
	le *logrus.Entry,
	objStore kvtx.Store,
	backend *account_settings.StorageBackend,
) (provider_storage.BackendStore, error) {
	// Decrypt the account's storage credentials Secret.
	creds, err := t.a.storageManager.ReadStorageCredentials(ctx, backend)
	if err != nil {
		return nil, err
	}

	// Open an SQL or S3 backend store according to the backend location.
	if sqlLoc := backend.GetSql(); sqlLoc.SizeVT() != 0 {
		return provider_storage.BuildSQLBlockStore(ctx, le, sqlLoc, t.id, creds, 0)
	}
	if s3Loc := backend.GetS3(); s3Loc.SizeVT() != 0 {
		idxStore := kvtx_prefixer.NewPrefixer(objStore, []byte("byo-s3-index/"))
		packStore, _, err := provider_storage.BuildS3BlockStore(le, s3Loc, t.id, creds, idxStore, false)
		return packStore, err
	}
	return nil, errors.New("unsupported storage backend location")
}
