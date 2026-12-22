package provider_local

import (
	"context"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// storageRelease references a block store whose objects remain on a storage
// backend it left.
type storageRelease struct {
	blockStoreID string
	backendID    string
}

// newStorageReleases builds the routines that delete released block stores
// from their backends' buckets, retrying failures with backoff.
func (a *ProviderAccount) newStorageReleases() *keyed.Keyed[storageRelease, struct{}] {
	return keyed.NewKeyedWithLogger(
		func(release storageRelease) (keyed.Routine, struct{}) {
			return func(ctx context.Context) error {
				return a.releaseBlockStore(ctx, release)
			}, struct{}{}
		},
		a.le.WithField("subsystem", "storage-releases"),
		keyed.WithRetry[storageRelease, struct{}](&backoff.Backoff{
			BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		}),
	)
}

// pendingStorageReleases returns the releases the settings record.
func pendingStorageReleases(settings *account_settings.AccountSettings) []storageRelease {
	releases := make([]storageRelease, len(settings.GetStorageReleases()))
	for i, release := range settings.GetStorageReleases() {
		releases[i] = storageRelease{
			blockStoreID: release.GetBlockStoreId(),
			backendID:    release.GetStorageBackendId(),
		}
	}
	return releases
}

// releaseBlockStore deletes a released block store's objects from the
// backend's bucket, unless the backend keeps every block, then completes the
// release in the account settings.
//
// The settings cancel a release when the store returns to the backend, and
// the routine stops when its release leaves the settings. A device that
// returns the store while another device deletes can still lose the objects
// it uploads meanwhile. Its local copy remains.
func (a *ProviderAccount) releaseBlockStore(ctx context.Context, release storageRelease) error {
	// Read the account settings and stop when the backend is already gone.
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	backend := settings.FindStorageBackend(release.backendID)
	if backend == nil {
		return nil
	}

	// Read the backend credentials and delete the released block store's
	// objects, unless the backend keeps every block: a database only adds
	// rows, an FTPS directory and a Google Drive folder only add packfiles,
	// and a bucket that keeps its packfiles never deletes one.
	keeps := backend.GetSql().SizeVT() != 0 || backend.GetFtps().SizeVT() != 0 || backend.GetGdrive().SizeVT() != 0
	if !keeps && !backend.GetS3().GetKeepPacks() {
		creds, err := a.storageManager.ReadStorageCredentials(ctx, backend)
		if err != nil {
			return err
		}
		err = deleteS3BlockStore(ctx, backend.GetS3(), release.blockStoreID, creds)
		if errors.Is(err, ErrRemoteStorageRefused) {
			a.le.WithError(err).WithField("bstore-id", release.blockStoreID).Warn("storage release refused, keeping the store's objects and the release pending")
			<-ctx.Done()
			return context.Cause(ctx)
		}
		if err != nil {
			return err
		}
	}

	// Complete the storage release in the account settings.
	return a.commitAccountSettingsOps(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_CompleteStorageRelease{
			CompleteStorageRelease: &account_settings.BlockStorePlacement{
				BlockStoreId:     release.blockStoreID,
				StorageBackendId: release.backendID,
			},
		},
	})
}
