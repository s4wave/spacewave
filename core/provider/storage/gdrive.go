package storage

import (
	"context"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// GdriveSignIn names the Google Drive sign-in and root folder of a new Drive
// backend.
type GdriveSignIn struct {
	// ClientID is the user's Google Cloud OAuth client ID. Empty with
	// ReuseBackendID set.
	ClientID string
	// ClientSecret is the user's Google Cloud OAuth client secret. Empty with
	// ReuseBackendID set.
	ClientSecret string
	// RefreshToken is the refresh token of a new device sign-in. Empty with
	// ReuseBackendID set.
	RefreshToken string
	// ReuseBackendID names a saved Drive backend whose sign-in the new
	// backend copies, since Google keeps only so many refresh tokens per
	// account and client.
	ReuseBackendID string
	// CreateFolder names the folder in My Drive to find or create as the
	// root folder when the location names none.
	CreateFolder string
}

// CheckGdriveLocation reads the location's root folder and lists it with the
// credentials' OAuth client and refresh token. A refused sign-in is a
// credentials rejection whose detail asks for a new sign-in.
func CheckGdriveLocation(
	ctx context.Context,
	location *account_settings.GdriveLocation,
	creds *block_store_s3.Credentials,
) *block_store_s3.CheckResult {
	oauthClient := block_store_gdrive.OAuthClient{
		ClientID:     creds.GetGdriveClientId(),
		ClientSecret: creds.GetGdriveClientSecret(),
	}
	client, err := block_store_gdrive.NewSignedInClient(location.GetRootFolderId(), oauthClient, creds.GetGdriveRefreshToken())
	if err == nil {
		err = client.CheckRoot(ctx)
	}
	return gdriveCheckResult(err)
}

// gdriveCheckResult classifies the outcome of a Drive call.
func gdriveCheckResult(err error) *block_store_s3.CheckResult {
	switch {
	case err == nil:
		return &block_store_s3.CheckResult{Outcome: block_store_s3.CheckOutcome_CHECK_OUTCOME_OK}
	case errors.Is(err, block_store_gdrive.ErrSignInAgain):
		return &block_store_s3.CheckResult{
			Outcome: block_store_s3.CheckOutcome_CHECK_OUTCOME_CREDENTIALS_REJECTED,
			Detail:  block_store_gdrive.ErrSignInAgain.Error(),
		}
	case errors.Is(err, block_store_s3.ErrNotFound):
		return &block_store_s3.CheckResult{
			Outcome: block_store_s3.CheckOutcome_CHECK_OUTCOME_BUCKET_NOT_FOUND,
			Detail:  err.Error(),
		}
	default:
		return &block_store_s3.CheckResult{Outcome: block_store_s3.CheckOutcome_CHECK_OUTCOME_FAILED, Detail: err.Error()}
	}
}

// AddGdriveStorageBackend signs the new backend in to Google Drive with a new
// refresh token or a saved Drive backend's, finds or creates its root folder
// when asked, checks that it lists the folder, and saves the backend and its
// refresh token in a new credential Secret. It returns an empty id and the
// failed check when the folder or the check fails. It fails while the account
// refuses remote storage.
func (m *Manager) AddGdriveStorageBackend(
	ctx context.Context,
	displayName string,
	location *account_settings.GdriveLocation,
	signIn GdriveSignIn,
	setDefault bool,
) (string, *block_store_s3.CheckResult, error) {
	// Refuse the sign-in before it reaches Google.
	if m.refuseRemote != nil {
		if err := m.refuseRemote("gdrive", location.GetRootFolderId()); err != nil {
			return "", nil, err
		}
	}

	// Reject a taken name before touching Drive, so no folder is left behind.
	if err := m.checkNewName(ctx, displayName); err != nil {
		return "", nil, err
	}
	location = location.CloneVT()
	if location == nil {
		location = &account_settings.GdriveLocation{}
	}

	// Take the refresh token of the new sign-in or of the saved backend.
	creds, err := m.gdriveCredentials(ctx, location, signIn)
	if err != nil {
		return "", nil, err
	}

	// Find or create the root folder in My Drive when none is named.
	if location.GetRootFolderId() == "" && signIn.CreateFolder != "" {
		folderID, err := ensureGdriveFolder(ctx, creds, signIn.CreateFolder)
		if err != nil {
			return "", gdriveCheckResult(err), nil
		}
		location.RootFolderId = folderID
	}
	if err := location.Validate(); err != nil {
		return "", nil, err
	}

	// Check the folder and save the backend with its credential Secret.
	return m.addBackend(ctx, &account_settings.StorageBackend{
		DisplayName: displayName,
		Gdrive:      location,
	}, creds, setDefault)
}

// gdriveCredentials returns the credentials of a new Drive backend: the new
// sign-in's refresh token, or a copy of the saved Drive backend's, whose
// account label the location takes when it has none.
func (m *Manager) gdriveCredentials(
	ctx context.Context,
	location *account_settings.GdriveLocation,
	signIn GdriveSignIn,
) (*block_store_s3.Credentials, error) {
	// Use the new sign-in's OAuth client and refresh token.
	if signIn.ReuseBackendID == "" {
		if signIn.RefreshToken == "" {
			return nil, errors.New("a google drive sign-in or a drive backend to reuse is required")
		}
		if signIn.ClientID == "" || signIn.ClientSecret == "" {
			return nil, block_store_gdrive.ErrOAuthNotConfigured
		}
		return &block_store_s3.Credentials{
			GdriveRefreshToken: signIn.RefreshToken,
			GdriveClientId:     signIn.ClientID,
			GdriveClientSecret: signIn.ClientSecret,
		}, nil
	}
	if signIn.RefreshToken != "" || signIn.ClientID != "" || signIn.ClientSecret != "" {
		return nil, errors.New("choose a new google drive sign-in or a drive backend to reuse, not both")
	}

	// Find the saved Drive backend.
	settings, _, err := m.acc.GetAccountSettingsStore().Read(ctx)
	if err != nil {
		return nil, err
	}
	source := settings.FindStorageBackend(signIn.ReuseBackendID)
	if source == nil {
		return nil, errors.Wrap(account_settings.ErrStorageBackendNotFound, signIn.ReuseBackendID)
	}
	if source.GetGdrive().SizeVT() == 0 {
		return nil, errors.Errorf("storage backend %q is not a google drive backend", source.GetDisplayName())
	}

	// Copy its OAuth client and refresh token, and its account label when the
	// location has none.
	saved, err := m.ReadStorageCredentials(ctx, source)
	if err != nil {
		return nil, err
	}
	if saved.GetGdriveRefreshToken() == "" || saved.GetGdriveClientId() == "" || saved.GetGdriveClientSecret() == "" {
		return nil, errors.Errorf("storage backend %q keeps no google drive sign-in", source.GetDisplayName())
	}
	if location.GetAccountLabel() == "" {
		location.AccountLabel = source.GetGdrive().GetAccountLabel()
	}
	return &block_store_s3.Credentials{
		GdriveRefreshToken: saved.GetGdriveRefreshToken(),
		GdriveClientId:     saved.GetGdriveClientId(),
		GdriveClientSecret: saved.GetGdriveClientSecret(),
	}, nil
}

// ensureGdriveFolder returns the id of the folder named name in My Drive,
// creating it when missing.
func ensureGdriveFolder(ctx context.Context, creds *block_store_s3.Credentials, name string) (string, error) {
	oauthClient := block_store_gdrive.OAuthClient{
		ClientID:     creds.GetGdriveClientId(),
		ClientSecret: creds.GetGdriveClientSecret(),
	}
	client, err := block_store_gdrive.NewSignedInClient(block_store_gdrive.MyDriveFolderID, oauthClient, creds.GetGdriveRefreshToken())
	if err != nil {
		return "", err
	}
	return client.EnsureFolder(ctx, block_store_gdrive.MyDriveFolderID, name)
}
