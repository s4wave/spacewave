package provider_local

import (
	"context"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/sobject"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// AddStorageBackend checks the bucket with the credentials and, when the check
// passes, keeps the credentials in a storage credential Secret owned by the
// account and records the backend in the account settings. It returns the new
// backend id, or an empty id when the check failed.
func (a *ProviderAccount) AddStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.S3Location,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	return a.storageManager.AddStorageBackend(ctx, displayName, location, creds, setDefault)
}

// AddSQLStorageBackend checks the database with the credentials, whose access
// key id is the database user and secret access key the password, and records
// the backend as AddStorageBackend does. The check creates the blocks table.
func (a *ProviderAccount) AddSQLStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.SqlLocation,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	return a.storageManager.AddSQLStorageBackend(ctx, displayName, location, creds, setDefault)
}

// AddGdriveStorageBackend signs the backend in to Google Drive with a new
// refresh token or a saved Drive backend's, finds or creates its root folder
// when asked, and saves the backend after it lists the folder, keeping the
// refresh token in a storage credential Secret owned by the account. It fails
// while remote storage is refused, since the sign-in reaches Google.
func (a *ProviderAccount) AddGdriveStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.GdriveLocation,
	signIn provider_storage.GdriveSignIn,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	// Refuse the sign-in before it reaches Google.
	if err := refuseRemote("gdrive", location.GetRootFolderId()); err != nil {
		return "", nil, err
	}

	// Sign in, check the folder and save the backend.
	return a.storageManager.AddGdriveStorageBackend(ctx, displayName, location, signIn, setDefault)
}

// CheckStorageBackend runs the connectivity check against a saved backend.
func (a *ProviderAccount) CheckStorageBackend(ctx context.Context, backendID string) (*block_store_s3.CheckResult, error) {
	return a.storageManager.CheckStorageBackend(ctx, backendID)
}

// checkStorageLocation runs the connectivity check of the backend's bucket,
// database, FTPS directory or Google Drive folder.
func checkStorageLocation(
	ctx context.Context,
	backend *account_settings.StorageBackend,
	creds *block_store_s3.Credentials,
) *block_store_s3.CheckResult {
	if location := backend.GetSql(); location.SizeVT() != 0 {
		return CheckSQLLocation(ctx, location, creds)
	}
	if location := backend.GetFtps(); location.SizeVT() != 0 {
		return CheckFTPSLocation(ctx, location)
	}
	if location := backend.GetGdrive(); location.SizeVT() != 0 {
		if err := refuseRemote("gdrive", location.GetRootFolderId()); err != nil {
			return &block_store_s3.CheckResult{Outcome: block_store_s3.CheckOutcome_CHECK_OUTCOME_FAILED, Detail: err.Error()}
		}
		return provider_storage.CheckGdriveLocation(ctx, location, creds)
	}
	return CheckS3Location(ctx, backend.GetS3(), creds)
}

// ReadStorageCredentials decrypts the credentials of a storage backend.
func (a *ProviderAccount) ReadStorageCredentials(
	ctx context.Context,
	backend *account_settings.StorageBackend,
) (*block_store_s3.Credentials, error) {
	return a.storageManager.ReadStorageCredentials(ctx, backend)
}

// releaseStorageBackendStore deletes a released block store from its backend.
func (a *ProviderAccount) releaseStorageBackendStore(ctx context.Context, blockStoreID, backendID string) error {
	return a.releaseBlockStore(ctx, storageRelease{blockStoreID: blockStoreID, backendID: backendID})
}

// RemoveStorageBackend removes a backend that holds no Space and deletes its
// credential Secret. While Spaces are placed on it, the error lists them.
func (a *ProviderAccount) RemoveStorageBackend(ctx context.Context, backendID string) error {
	return a.storageManager.RemoveStorageBackend(ctx, backendID)
}

// SetDefaultStorageBackend selects the backend new Spaces use, or the
// account's own storage when backendID is empty.
func (a *ProviderAccount) SetDefaultStorageBackend(ctx context.Context, backendID string) error {
	return a.storageManager.SetDefaultStorageBackend(ctx, backendID)
}

// SetStorageBackendPricing overrides the price list storage reclaim uses for
// a backend, or returns it to the published prices of the endpoint's service
// when pricing is nil. The backend's open stores reopen with the new prices.
func (a *ProviderAccount) SetStorageBackendPricing(
	ctx context.Context,
	backendID string,
	pricing *block_store_s3.Pricing,
) error {
	return a.storageManager.SetStorageBackendPricing(ctx, backendID, pricing)
}

// ResolveNewSpaceStorageBackend returns the backend a new Space's blocks go on:
// the requested backend, else the account's default backend, else none. When
// accountStorage is set, returns none.
func (a *ProviderAccount) ResolveNewSpaceStorageBackend(ctx context.Context, requestedID string, accountStorage bool) (string, error) {
	return a.storageManager.ResolveNewSpaceStorageBackend(ctx, requestedID, accountStorage)
}

// PlaceBlockStore places a block store on a storage backend with its cache
// settings. An empty backend id returns the store to the account's own
// storage.
func (a *ProviderAccount) PlaceBlockStore(ctx context.Context, placement *account_settings.BlockStorePlacement) error {
	return a.storageManager.PlaceBlockStore(ctx, placement)
}

// SobjectBlockStoreID returns the block store ID for a SharedObject ID.
func (a *ProviderAccount) SobjectBlockStoreID(sharedObjectID string) string {
	return SobjectBlockStoreID(sharedObjectID)
}

// WatchStorageUploadStatus streams upload progress using the shared provider
// storage UploadStatus type.
func (a *ProviderAccount) WatchStorageUploadStatus(
	ctx context.Context,
	sharedObjectID string,
	fn func(provider_storage.UploadStatus) error,
) error {
	return a.WatchUploadStatus(ctx, sharedObjectID, func(status UploadStatus) error {
		return fn(provider_storage.UploadStatus{
			Backend: status.Backend,
			Status:  status.Status,
		})
	})
}

// MoveStorage moves a SharedObject's blocks using the shared provider storage
// MoveProgress type.
func (a *ProviderAccount) MoveStorage(
	ctx context.Context,
	sharedObjectID string,
	backendID string,
	fn func(provider_storage.MoveProgress) error,
) error {
	return a.MoveSpaceStorage(ctx, sharedObjectID, backendID, func(progress MoveProgress) error {
		return fn(provider_storage.MoveProgress{
			Phase:   provider_storage.MovePhase(progress.Phase),
			Fetched: progress.Fetched,
			Total:   progress.Total,
			Upload: provider_storage.UploadStatus{
				Backend: progress.Upload.Backend,
				Status:  progress.Upload.Status,
			},
		})
	})
}

// _ asserts ProviderAccount satisfies provider_storage.BackendProvider.
var _ provider_storage.BackendProvider = (*ProviderAccount)(nil)

// commitAccountSettingsOps commits each op to the account settings in order.
func (a *ProviderAccount) commitAccountSettingsOps(ctx context.Context, ops ...*account_settings.AccountSettingsOp) error {
	// Mount the account settings shared object and release it when the commit returns.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()

	// Commit each account-settings operation in order.
	for _, op := range ops {
		if err := commitAccountSettingsOp(ctx, so, op); err != nil {
			return err
		}
	}
	return nil
}

// WatchUploadStatus calls fn with the storage backend and upload status of a
// SharedObject's block store, then again after each change, until ctx ends
// or fn fails.
func (a *ProviderAccount) WatchUploadStatus(ctx context.Context, sharedObjectID string, fn func(UploadStatus) error) error {
	// Retain the shared object's block-store tracker and watch its upload status.
	blockStoreID := a.lookupSharedObjectBlockStoreID(sharedObjectID)
	if blockStoreID == "" {
		return sobject.ErrSharedObjectNotFound
	}
	tkrRef, tkr, _ := a.bstores.AddKeyRef(blockStoreID)
	defer tkrRef.Release()
	return tkr.watchUploadStatus(ctx, fn)
}

// UploadedBefore reports whether the storage backend of a SharedObject's
// mounted block store holds every block written before at, false when the
// store is not mounted. It mounts nothing.
func (a *ProviderAccount) UploadedBefore(ctx context.Context, sharedObjectID string, at time.Time) (bool, error) {
	// Find the mounted block store.
	tkr, ok := a.bstores.GetKey(a.lookupSharedObjectBlockStoreID(sharedObjectID))
	if !ok || tkr == nil {
		return false, nil
	}
	bs := tkr.bstoreCtr.GetValue()
	if bs == nil {
		return false, nil
	}
	return bs.UploadedBefore(ctx, at)
}

// PackaheadStats returns the packahead log of a SharedObject's mounted block
// store, false when the store is not mounted or keeps no log. It mounts
// nothing.
func (a *ProviderAccount) PackaheadStats(sharedObjectID string) (PackaheadStats, bool) {
	// Find the mounted block store.
	blockStoreID := a.lookupSharedObjectBlockStoreID(sharedObjectID)
	if blockStoreID == "" {
		return PackaheadStats{}, false
	}
	tkr, ok := a.bstores.GetKey(blockStoreID)
	if !ok || tkr == nil {
		return PackaheadStats{}, false
	}

	// Read its log's counts, if it keeps one.
	bs := tkr.bstoreCtr.GetValue()
	if bs == nil {
		return PackaheadStats{}, false
	}
	return bs.GetPackaheadStats()
}

// watchUploadStatus calls fn with each upload status of the tracker's mounted
// handle, following the handle across remounts.
func (t *bstoreTracker) watchUploadStatus(ctx context.Context, fn func(UploadStatus) error) error {
	for {
		bs, err := t.bstoreCtr.WaitValue(ctx, nil)
		if err != nil {
			return err
		}

		// Follow the handle until the tracker replaces it.
		handleCtx, handleCancel := context.WithCancel(ctx)
		go func() {
			_, _ = t.bstoreCtr.WaitValueChange(handleCtx, bs, nil)
			handleCancel()
		}()
		err = watchHandleUploadStatus(handleCtx, bs, fn)
		handleCancel()
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
}

// watchHandleUploadStatus calls fn with each upload status of one handle.
func watchHandleUploadStatus(ctx context.Context, bs *BlockStore, fn func(UploadStatus) error) error {
	for {
		status, changed := bs.GetUploadStatus()
		if err := fn(status); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-changed:
		}
	}
}
