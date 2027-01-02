package storage

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/scrub"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	"github.com/s4wave/spacewave/core/sobject"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/sirupsen/logrus"
)

// LocationChecker probes a storage backend location with credentials.
type LocationChecker func(
	ctx context.Context,
	backend *account_settings.StorageBackend,
	creds *block_store_s3.Credentials,
) *block_store_s3.CheckResult

// ReleaseHook deletes a previously released block store from its backend.
type ReleaseHook func(ctx context.Context, blockStoreID, backendID string) error

// RemoteGate refuses an operation that would reach a remote storage service,
// given the backend kind and where it lives.
type RemoteGate func(kind, where string) error

// Account supplies the provider-account operations Manager requires.
type Account interface {
	provider.ProviderAccount
	accountsettings.StoreProvider
	sobject.SharedObjectProvider
}

// Manager implements provider-agnostic storage backend CRUD, credential
// Secret management, default selection, and block-store placement.
type Manager struct {
	// b is the controller bus used to read and create Secret SharedObjects.
	b bus.Bus
	// le logs non-fatal cleanup warnings.
	le *logrus.Entry
	// acc is the owning provider account.
	acc Account
	// checkLocation probes an S3, SQL, FTPS or Google Drive storage location.
	checkLocation LocationChecker
	// releaseStore deletes objects of a released block store before removal.
	releaseStore ReleaseHook
	// refuseRemote gates a sign-in to a remote service; nil refuses nothing.
	refuseRemote RemoteGate
}

// NewManager constructs a storage backend Manager for acc.
func NewManager(
	b bus.Bus,
	le *logrus.Entry,
	acc Account,
	checkLocation LocationChecker,
	releaseStore ReleaseHook,
	refuseRemote RemoteGate,
) *Manager {
	if checkLocation == nil {
		checkLocation = defaultCheckLocation
	}
	return &Manager{
		b:             b,
		le:            le,
		acc:           acc,
		checkLocation: checkLocation,
		releaseStore:  releaseStore,
		refuseRemote:  refuseRemote,
	}
}

// defaultCheckLocation probes S3, SQL or Google Drive locations directly.
func defaultCheckLocation(
	ctx context.Context,
	backend *account_settings.StorageBackend,
	creds *block_store_s3.Credentials,
) *block_store_s3.CheckResult {
	if location := backend.GetSql(); location.SizeVT() != 0 {
		return CheckSQLLocation(ctx, location, creds, 0)
	}
	if location := backend.GetGdrive(); location.SizeVT() != 0 {
		return CheckGdriveLocation(ctx, location, creds)
	}
	return CheckS3Location(ctx, backend.GetS3(), creds)
}

// AddStorageBackend probes an S3 bucket and saves the backend and its
// credential Secret in AccountSettings.
func (m *Manager) AddStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.S3Location,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	if err := location.Validate(); err != nil {
		return "", nil, err
	}
	return m.addBackend(ctx, &account_settings.StorageBackend{
		DisplayName: displayName,
		S3:          location.CloneVT(),
	}, creds, setDefault)
}

// AddSQLStorageBackend probes a SQL database and saves the backend and its
// credential Secret in AccountSettings.
func (m *Manager) AddSQLStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.SqlLocation,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	if err := location.Validate(); err != nil {
		return "", nil, err
	}
	return m.addBackend(ctx, &account_settings.StorageBackend{
		DisplayName: displayName,
		Sql:         location.CloneVT(),
	}, creds, setDefault)
}

// addBackend validates the display name, probes the backend, stores its
// credentials in an account-owned Secret, and commits the AccountSettings ops.
func (m *Manager) addBackend(
	ctx context.Context,
	backend *account_settings.StorageBackend,
	creds *block_store_s3.Credentials,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	// Reject blank or duplicate display names before probing the backend.
	displayName := backend.GetDisplayName()
	if err := m.checkNewName(ctx, displayName); err != nil {
		return "", nil, err
	}

	// Refuse to save the backend unless its connectivity probe succeeds.
	check := m.checkLocation(ctx, backend, creds)
	if check.GetOutcome() != block_store_s3.CheckOutcome_CHECK_OUTCOME_OK {
		return "", check, nil
	}

	// Store the credentials in an encrypted Secret owned by this account and
	// scrub the serialized plaintext once stored.
	credData, err := creds.MarshalVT()
	if err != nil {
		return "", nil, err
	}
	defer scrub.Scrub(credData)
	credential, err := s4wave_secret.CreateSecretObject(ctx, m.b, m.acc, s4wave_secret.CreateSecretOptions{
		DisplayName: displayName,
		Kind:        s4wave_secret.SecretKindStorageCredential,
		ContentType: s4wave_secret.StorageCredentialContentType,
		Value:       credData,
	})
	if err != nil {
		return "", nil, errors.Wrap(err, "create storage credential")
	}

	// Commit the backend record and clean up the Secret if the commit fails.
	backend = backend.CloneVT()
	backend.Id, backend.Credential = ulid.NewULID(), credential
	ops := []*account_settings.AccountSettingsOp{{
		Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{UpsertStorageBackend: backend},
	}}
	if setDefault {
		ops = append(ops, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_SetDefaultStorageBackend{
				SetDefaultStorageBackend: &account_settings.SetDefaultStorageBackendOp{
					StorageBackendId: backend.GetId(),
				},
			},
		})
	}
	if _, err := m.acc.GetAccountSettingsStore().Commit(ctx, ops...); err != nil {
		if delErr := m.acc.DeleteSharedObject(ctx, credential.GetNestedSharedObjectId()); delErr != nil && m.le != nil {
			m.le.WithError(delErr).Warn("unable to delete unused storage credential")
		}
		return "", nil, err
	}
	return backend.GetId(), check, nil
}

// checkNewName rejects a blank display name or one a saved backend has.
func (m *Manager) checkNewName(ctx context.Context, displayName string) error {
	// Require a name.
	if displayName == "" {
		return errors.New("display name is required")
	}

	// Refuse a name a saved backend already has.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return err
	}
	if settings.FindStorageBackendByName(displayName) != nil {
		return errors.Errorf("a storage backend named %q already exists", displayName)
	}
	return nil
}

// CheckStorageBackend probes a saved storage backend using its stored Secret.
func (m *Manager) CheckStorageBackend(ctx context.Context, backendID string) (*block_store_s3.CheckResult, error) {
	// Load the saved backend from AccountSettings.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return nil, err
	}
	backend := settings.FindStorageBackend(backendID)
	if backend == nil {
		return nil, account_settings.ErrStorageBackendNotFound
	}

	// Decrypt the credential Secret unless the backend uses netrc (FTPS).
	var creds *block_store_s3.Credentials
	if backend.GetFtps().SizeVT() == 0 {
		creds, err = m.ReadStorageCredentials(ctx, backend)
		if err != nil {
			return nil, err
		}
	}
	return m.checkLocation(ctx, backend, creds), nil
}

// ReadStorageCredentials decrypts the credentials Secret of backend.
func (m *Manager) ReadStorageCredentials(
	ctx context.Context,
	backend *account_settings.StorageBackend,
) (*block_store_s3.Credentials, error) {
	// Verify the Secret kind before reading its payload.
	credential := backend.GetCredential()
	if credential.GetKind() != s4wave_secret.SecretKindStorageCredential {
		return nil, s4wave_secret.ErrSecretKindMismatch
	}
	payload, err := s4wave_secret.ReadSecretPayload(ctx, m.b, credential)
	if err != nil {
		return nil, errors.Wrap(err, "read storage credential")
	}
	defer scrub.Scrub(payload.GetValue())

	// Unmarshal the protobuf S3 credentials payload.
	creds := &block_store_s3.Credentials{}
	if err := creds.UnmarshalVT(payload.GetValue()); err != nil {
		return nil, errors.Wrap(err, "decode storage credential")
	}
	return creds, nil
}

// RemoveStorageBackend removes an unused backend, deletes pending released
// block stores from it, and deletes its credential Secret.
func (m *Manager) RemoveStorageBackend(ctx context.Context, backendID string) error {
	// Load AccountSettings and verify the backend exists and holds no Spaces.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return err
	}
	backend := settings.FindStorageBackend(backendID)
	if backend == nil {
		return account_settings.ErrStorageBackendNotFound
	}
	if err := settings.CheckStorageBackendUnused(backendID); err != nil {
		return err
	}

	// Delete objects for pending released stores before dropping credentials.
	if m.releaseStore != nil {
		for _, release := range settings.GetStorageReleases() {
			if release.GetStorageBackendId() != backendID {
				continue
			}
			if err := m.releaseStore(ctx, release.GetBlockStoreId(), backendID); err != nil && m.le != nil {
				m.le.WithError(err).WithField("bstore-id", release.GetBlockStoreId()).
					Warn("unable to delete released block store from the bucket")
			}
		}
	}

	// Commit backend removal before deleting the credential Secret.
	if _, err := m.acc.GetAccountSettingsStore().Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_RemoveStorageBackend{
			RemoveStorageBackend: &account_settings.RemoveStorageBackendOp{StorageBackendId: backendID},
		},
	}); err != nil {
		return err
	}
	err = m.acc.DeleteSharedObject(ctx, backend.GetCredential().GetNestedSharedObjectId())
	if err != nil && !errors.Is(err, sobject.ErrSharedObjectNotFound) {
		return errors.Wrap(err, "delete storage credential")
	}
	return nil
}

// SetDefaultStorageBackend selects the default backend for new Spaces, or
// provider default storage when backendID is empty.
func (m *Manager) SetDefaultStorageBackend(ctx context.Context, backendID string) error {
	_, err := m.acc.GetAccountSettingsStore().Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_SetDefaultStorageBackend{
			SetDefaultStorageBackend: &account_settings.SetDefaultStorageBackendOp{
				StorageBackendId: backendID,
			},
		},
	})
	return err
}

// SetStorageBackendPricing overrides the reclaim price list for an S3 backend.
func (m *Manager) SetStorageBackendPricing(
	ctx context.Context,
	backendID string,
	pricing *block_store_s3.Pricing,
) error {
	// Resolve the backend and require it to be an S3 bucket.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return err
	}
	backend := settings.FindStorageBackend(backendID)
	if backend == nil {
		return account_settings.ErrStorageBackendNotFound
	}
	if backend.GetS3().SizeVT() == 0 {
		return errors.New("only a bucket storage backend has a price list")
	}

	// Commit the updated price list to AccountSettings.
	backend = backend.CloneVT()
	backend.S3.Pricing = pricing.CloneVT()
	_, err = m.acc.GetAccountSettingsStore().Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertStorageBackend{UpsertStorageBackend: backend},
	})
	return err
}

// ResolveNewSpaceStorageBackend returns the backend ID a new Space should use,
// or empty when it stays on the provider's default storage.
func (m *Manager) ResolveNewSpaceStorageBackend(
	ctx context.Context,
	requestedID string,
	accountStorage bool,
) (string, error) {
	// Reject conflicting explicit backend and account-storage flags.
	if accountStorage {
		if requestedID != "" {
			return "", errors.New("choose a storage backend or account storage, not both")
		}
		return "", nil
	}

	// Resolve the requested backend or fall back to the account default.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return "", err
	}
	if requestedID == "" {
		return settings.GetDefaultStorageBackendId(), nil
	}
	if settings.FindStorageBackend(requestedID) == nil {
		return "", errors.Wrap(account_settings.ErrStorageBackendNotFound, requestedID)
	}
	return requestedID, nil
}

// PlaceBlockStore commits a block-store placement to AccountSettings.
func (m *Manager) PlaceBlockStore(ctx context.Context, placement *account_settings.BlockStorePlacement) error {
	_, err := m.acc.GetAccountSettingsStore().Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_SetBlockStorePlacement{
			SetBlockStorePlacement: placement,
		},
	})
	return err
}
