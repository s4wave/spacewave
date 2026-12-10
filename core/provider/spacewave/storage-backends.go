package provider_spacewave

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// AddStorageBackend probes an S3 bucket and saves the backend and its
// credential Secret in the cloud account's AccountSettings SharedObject.
func (a *ProviderAccount) AddStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.S3Location,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	return a.storageManager.AddStorageBackend(ctx, displayName, location, creds, setDefault)
}

// AddGdriveStorageBackend signs the backend in to Google Drive with a new
// refresh token or a saved Drive backend's, finds or creates its root folder
// when asked, and saves the backend after it lists the folder, keeping the
// refresh token in the cloud account's credential Secret.
func (a *ProviderAccount) AddGdriveStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.GdriveLocation,
	signIn provider_storage.GdriveSignIn,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	return a.storageManager.AddGdriveStorageBackend(ctx, displayName, location, signIn, setDefault)
}

// AddSQLStorageBackend probes a SQL database and saves the backend and its
// credential Secret in the cloud account's AccountSettings SharedObject.
func (a *ProviderAccount) AddSQLStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.SqlLocation,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	return a.storageManager.AddSQLStorageBackend(ctx, displayName, location, creds, setDefault)
}

// CheckStorageBackend probes a saved storage backend using its stored Secret.
func (a *ProviderAccount) CheckStorageBackend(
	ctx context.Context,
	backendID string,
) (*block_store_s3.CheckResult, error) {
	return a.storageManager.CheckStorageBackend(ctx, backendID)
}

// ReadStorageCredentials decrypts the credential Secret of backend.
func (a *ProviderAccount) ReadStorageCredentials(
	ctx context.Context,
	backend *account_settings.StorageBackend,
) (*block_store_s3.Credentials, error) {
	return a.storageManager.ReadStorageCredentials(ctx, backend)
}

// RemoveStorageBackend removes an unused backend and deletes its Secret.
func (a *ProviderAccount) RemoveStorageBackend(ctx context.Context, backendID string) error {
	return a.storageManager.RemoveStorageBackend(ctx, backendID)
}

// SetDefaultStorageBackend selects the default backend for new Spaces.
func (a *ProviderAccount) SetDefaultStorageBackend(ctx context.Context, backendID string) error {
	return a.storageManager.SetDefaultStorageBackend(ctx, backendID)
}

// SetStorageBackendPricing overrides the reclaim price list for an S3 backend.
func (a *ProviderAccount) SetStorageBackendPricing(
	ctx context.Context,
	backendID string,
	pricing *block_store_s3.Pricing,
) error {
	return a.storageManager.SetStorageBackendPricing(ctx, backendID, pricing)
}

// ResolveNewSpaceStorageBackend resolves the backend ID for a new Space.
func (a *ProviderAccount) ResolveNewSpaceStorageBackend(
	ctx context.Context,
	requestedID string,
	accountStorage bool,
) (string, error) {
	return a.storageManager.ResolveNewSpaceStorageBackend(ctx, requestedID, accountStorage)
}

// PlaceBlockStore updates a block store's placement in AccountSettings.
func (a *ProviderAccount) PlaceBlockStore(
	ctx context.Context,
	placement *account_settings.BlockStorePlacement,
) error {
	return a.storageManager.PlaceBlockStore(ctx, placement)
}

// SobjectBlockStoreID returns the block store ID for a SharedObject ID.
func (a *ProviderAccount) SobjectBlockStoreID(sharedObjectID string) string {
	return SobjectBlockStoreID(sharedObjectID)
}

// releaseStorageBackendStore deletes a released block store's objects from S3.
func (a *ProviderAccount) releaseStorageBackendStore(
	ctx context.Context,
	blockStoreID string,
	backendID string,
) error {
	// Resolve the backend and its decrypted credentials from AccountSettings.
	settings, _, err := a.accountSettingsStore.Read(ctx)
	if err != nil {
		return err
	}
	backend := settings.FindStorageBackend(backendID)
	if backend == nil {
		return account_settings.ErrStorageBackendNotFound
	}
	if backend.GetS3().SizeVT() == 0 {
		return nil
	}
	creds, err := a.ReadStorageCredentials(ctx, backend)
	if err != nil {
		return err
	}

	// Delete the block store's objects from the S3 bucket.
	return provider_storage.DeleteS3BlockStore(ctx, backend.GetS3(), blockStoreID, creds)
}

// WatchStorageUploadStatus streams the active backend and upload queue state
// for a SharedObject's block store.
func (a *ProviderAccount) WatchStorageUploadStatus(
	ctx context.Context,
	sharedObjectID string,
	fn func(provider_storage.UploadStatus) error,
) error {
	// Retain the SharedObject's block-store tracker and follow its handles.
	blockStoreID := SobjectBlockStoreID(sharedObjectID)
	tkrRef, tkr, _ := a.bstores.AddKeyRef(blockStoreID)
	defer tkrRef.Release()
	return tkr.watchUploadStatus(ctx, fn)
}

// MoveStorage moves a SharedObject's blocks to backendID (or Spacewave Cloud
// default storage when backendID is empty) and streams progress until done.
func (a *ProviderAccount) MoveStorage(
	ctx context.Context,
	sharedObjectID string,
	backendID string,
	fn func(provider_storage.MoveProgress) error,
) error {
	// Validate the destination backend against AccountSettings.
	blockStoreID := SobjectBlockStoreID(sharedObjectID)
	settings, _, err := a.accountSettingsStore.Read(ctx)
	if err != nil {
		return err
	}
	var destBackend *account_settings.StorageBackend
	if backendID != "" {
		destBackend = settings.FindStorageBackend(backendID)
		if destBackend == nil {
			return errors.Wrap(account_settings.ErrStorageBackendNotFound, backendID)
		}
	}

	// Retain the block-store tracker across the placement switch.
	tkrRef, tkr, _ := a.bstores.AddKeyRef(blockStoreID)
	defer tkrRef.Release()

	// Link the cloud public origin when a public Space moves to a public backend.
	if err := a.syncPublicOriginForPlacement(ctx, sharedObjectID, destBackend); err != nil {
		return err
	}

	// Commit the new placement when changing backends.
	since := time.Now().Round(0)
	placement := settings.FindBlockStorePlacement(blockStoreID)
	if placement.GetStorageBackendId() != backendID {
		next := &account_settings.BlockStorePlacement{
			BlockStoreId:     blockStoreID,
			StorageBackendId: backendID,
		}
		if backendID != "" {
			next.Cache = placement.GetCache().CloneVT()
		}
		if err := a.PlaceBlockStore(ctx, next); err != nil {
			return err
		}
	}

	// Wait for the destination backend to finish draining writes before Done.
	if backendID != "" {
		if err := waitMovedUpload(ctx, tkr, backendID, since, fn); err != nil {
			return err
		}
	}
	return fn(provider_storage.MoveProgress{Phase: provider_storage.MovePhaseDone})
}

// waitMovedUpload streams MovePhaseUpload until the remounted store on
// backendID has uploaded every block written before since.
func waitMovedUpload(
	ctx context.Context,
	tkr *bstoreTracker,
	backendID string,
	since time.Time,
	fn func(provider_storage.MoveProgress) error,
) error {
	// Watch upload status across the remount until the destination drains.
	errMoved := errors.New("moved")
	err := tkr.watchUploadStatus(ctx, func(status provider_storage.UploadStatus) error {
		if status.Backend.GetId() != backendID {
			return nil
		}
		if err := fn(provider_storage.MoveProgress{
			Phase:  provider_storage.MovePhaseUpload,
			Upload: status,
		}); err != nil {
			return err
		}
		if status.Pending == 0 && status.Err == nil {
			if bs := tkr.bstoreCtr.GetValue(); bs != nil {
				if done, err := bs.UploadedBefore(ctx, since); err != nil {
					return err
				} else if done {
					return errMoved
				}
			}
		}
		return nil
	})
	if errors.Is(err, errMoved) {
		return nil
	}
	return err
}

// syncPublicOriginForPlacement links the Space's cloud PublicOrigin when a
// publicly readable Space is placed on an S3 StorageBackend with a PublicUrl.
func (a *ProviderAccount) syncPublicOriginForPlacement(
	ctx context.Context,
	sharedObjectID string,
	backend *account_settings.StorageBackend,
) error {
	// Skip unless the destination is an S3 backend with a public-read URL.
	if backend == nil || backend.GetS3().GetPublicUrl() == "" {
		return nil
	}
	metadata, err := a.GetSharedObjectMetadata(ctx, sharedObjectID)
	if err != nil || !metadata.GetPublicRead() {
		return nil
	}

	// Decrypt the backend credentials and open the cloud session client.
	creds, err := a.ReadStorageCredentials(ctx, backend)
	if err != nil {
		return err
	}
	cli, err := a.GetSessionClient()
	if err != nil {
		return err
	}

	// Build the endpoint URL and link the public origin on Spacewave Cloud.
	s3Loc := backend.GetS3()
	endpoint := s3Loc.GetEndpoint()
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		if s3Loc.GetDisableSsl() {
			endpoint = "http://" + endpoint
		} else {
			endpoint = "https://" + endpoint
		}
	}
	_, err = cli.LinkPublicOrigin(ctx, sharedObjectID, &s4wave_provider_spacewave.PublicOriginLink{
		Endpoint:        endpoint,
		Region:          s3Loc.GetRegion(),
		Bucket:          s3Loc.GetBucket(),
		AccessKeyId:     creds.GetAccessKeyId(),
		SecretAccessKey: creds.GetSecretAccessKey(),
		PublicBaseUrl:   s3Loc.GetPublicUrl(),
	})
	return err
}

// _ asserts ProviderAccount satisfies provider_storage.BackendProvider.
var _ provider_storage.BackendProvider = (*ProviderAccount)(nil)
