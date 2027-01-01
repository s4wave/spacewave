package provider_local

import (
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
)

// buildGdriveBlockStore opens the block store's packfile store in its folder
// below the location's root folder, signed in with the credentials' refresh
// token. The store keeps every packfile, since a Drive backup never deletes,
// and is the sole writer of its folder. index, when not nil, is the local KV
// that holds the store's entry cache and block location index.
func buildGdriveBlockStore(
	le *logrus.Entry,
	location *account_settings.GdriveLocation,
	blockStoreID string,
	creds *block_store_s3.Credentials,
	index kvtx.Store,
) (backendStore, error) {
	// Sign in to the root folder.
	client, err := signInGdrive(location, creds)
	if err != nil {
		return nil, err
	}

	// Open the store, keeping every packfile.
	return block_store_s3.NewPackStore(le, client, "", location.BlockStorePrefix(blockStoreID), &block_store_s3.PackStoreOptions{
		KeepPacks:     true,
		SoleWriter:    true,
		Index:         index,
		ReadOnlyIndex: serveOnly.Load(),
	}), nil
}

// signInGdrive signs in to the location's root folder with the credentials'
// refresh token, unless remote storage is refused.
func signInGdrive(location *account_settings.GdriveLocation, creds *block_store_s3.Credentials) (*block_store_gdrive.Client, error) {
	// Refuse the folder before the sign-in reaches Google.
	if err := refuseRemote("gdrive", location.GetRootFolderId()); err != nil {
		return nil, err
	}

	// Sign in with the OAuth client and refresh token.
	oauthClient := block_store_gdrive.OAuthClient{
		ClientID:     creds.GetGdriveClientId(),
		ClientSecret: creds.GetGdriveClientSecret(),
	}
	return block_store_gdrive.NewSignedInClient(location.GetRootFolderId(), oauthClient, creds.GetGdriveRefreshToken())
}
