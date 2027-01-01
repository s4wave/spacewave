package provider_local

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/sirupsen/logrus"
)

// logLines records every log line of a logger.
type logLines struct {
	mtx   sync.Mutex
	lines []string
}

// Levels returns every level.
func (l *logLines) Levels() []logrus.Level {
	return logrus.AllLevels
}

// Fire records the entry's formatted line.
func (l *logLines) Fire(entry *logrus.Entry) error {
	line, err := entry.String()
	if err != nil {
		return err
	}
	l.mtx.Lock()
	l.lines = append(l.lines, line)
	l.mtx.Unlock()
	return nil
}

// joined returns the recorded lines.
func (l *logLines) joined() string {
	l.mtx.Lock()
	defer l.mtx.Unlock()
	return strings.Join(l.lines, "")
}

// TestGdriveStorageBackend signs a local account in to a fake Google Drive
// with a device code, adds a Drive backend that creates its root folder and
// keeps the refresh token in its credential Secret, opens a working pack
// store on it, reuses the sign-in for a second backend, and asks for a new
// sign-in once the user revokes it. No token reaches a log line.
func TestGdriveStorageBackend(t *testing.T) {
	// Start a local account and record its log lines at every level.
	ctx := t.Context()
	_, _, acc, _, release := setupProviderAndSessionInternal(ctx, t)
	t.Cleanup(release)
	logs := &logLines{}
	logger := acc.le.Logger
	prevLevel := logger.GetLevel()
	prevHooks := logger.ReplaceHooks(make(logrus.LevelHooks))
	logger.AddHook(logs)
	logger.SetLevel(logrus.TraceLevel)
	t.Cleanup(func() {
		logger.ReplaceHooks(prevHooks)
		logger.SetLevel(prevLevel)
	})

	// Serve a fake Drive that accepts only the fake OAuth server's tokens.
	drive := gdrivetest.New(t)
	oauthClient := block_store_gdrive.OAuthClient{
		ClientID:     "local-test.apps.googleusercontent.com",
		ClientSecret: "local-test-secret",
	}
	oauth := gdrivetest.NewOAuth(t, oauthClient.ClientID, oauthClient.ClientSecret)
	drive.RequireBearer(oauth.ValidAccessToken)
	t.Cleanup(block_store_gdrive.SetEndpoints(block_store_gdrive.Endpoints{
		DeviceAuthURL: oauth.DeviceAuthURL(),
		TokenURL:      oauth.TokenURL(),
		API:           drive.URL(),
	}))

	// Sign in with a device code the fake approves after one pending poll.
	flow, err := block_store_gdrive.NewDeviceFlow(oauthClient)
	if err != nil {
		t.Fatal(err)
	}
	flow.Wait = func(context.Context, time.Duration) error { return nil }
	code, err := flow.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := flow.Poll(ctx, code)
	if err != nil {
		t.Fatal(err)
	}

	// Add the backend, creating its root folder in My Drive.
	backendID, check, err := acc.StorageBackends().AddGdriveStorageBackend(ctx, "drive", &account_settings.GdriveLocation{AccountLabel: "me@example.com"},
		provider_storage.GdriveSignIn{
			ClientID:     oauthClient.ClientID,
			ClientSecret: oauthClient.ClientSecret,
			RefreshToken: tok.RefreshToken,
			CreateFolder: "Spacewave",
		}, false)
	if err != nil {
		t.Fatal(err)
	}
	if backendID == "" {
		t.Fatalf("check failed: %v", check)
	}
	folders := drive.Lookup("Spacewave")
	if len(folders) != 1 {
		t.Fatalf("root folders = %v", folders)
	}

	// The settings name the folder; the Secret alone holds the token.
	settings, err := acc.readAccountSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := settings.FindStorageBackend(backendID)
	if backend.GetGdrive().GetRootFolderId() != folders[0].ID || backend.GetGdrive().GetAccountLabel() != "me@example.com" {
		t.Fatalf("backend = %v", backend)
	}
	creds, err := acc.StorageBackends().ReadStorageCredentials(ctx, backend)
	if err != nil {
		t.Fatal(err)
	}
	if creds.GetGdriveRefreshToken() != oauth.RefreshToken() ||
		creds.GetGdriveClientId() != oauthClient.ClientID ||
		creds.GetGdriveClientSecret() != oauthClient.ClientSecret ||
		creds.GetAccessKeyId() != "" {
		t.Fatal("the credential Secret does not hold the Google Drive OAuth credentials alone")
	}
	settingsJSON, err := settings.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(settingsJSON), oauth.RefreshToken()) || strings.Contains(string(settingsJSON), oauthClient.ClientSecret) {
		t.Fatal("the account settings hold the Google Drive secret or refresh token")
	}

	// Open the block store's pack store on the backend and write a batch.
	soRef, err := acc.CreateSharedObject(ctx, ulid.NewULID(), &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	blockStoreID := acc.lookupSharedObjectBlockStoreID(soRef.GetProviderResourceRef().GetId())
	tkrRef, tkr, _ := acc.bstores.AddKeyRef(blockStoreID)
	t.Cleanup(tkrRef.Release)
	opened, err := tkr.openBackendStore(ctx, backend)
	if err != nil {
		t.Fatal(err)
	}
	writer, ok := opened.store.(*block_store_s3.PackStore)
	if !ok {
		t.Fatalf("backend store is %T, want a pack store", opened.store)
	}
	data := []byte("block in a google drive pack")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: ref, Data: data, RefsKnown: true}}); err != nil {
		t.Fatal(err)
	}
	opened.store.Close()
	if packs := drive.Lookup("Spacewave/" + blockStoreID + "/packs"); len(packs) != 1 {
		t.Fatalf("packs folders = %v", packs)
	}

	// A reopened store reads the block back from Drive.
	reopened, err := tkr.openBackendStore(ctx, backend)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := reopened.store.GetBlock(ctx, ref)
	reopened.store.Close()
	if err != nil || !found || string(got) != string(data) {
		t.Fatalf("read back = %q, %v, %v", got, found, err)
	}

	// A second backend reuses the sign-in without a new device code, in a
	// Secret of its own, and takes the first backend's account label.
	polls := oauth.Polls()
	secondID, check, err := acc.StorageBackends().AddGdriveStorageBackend(ctx, "drive 2", nil,
		provider_storage.GdriveSignIn{ReuseBackendID: backendID, CreateFolder: "Spacewave 2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if secondID == "" {
		t.Fatalf("reuse check failed: %v", check)
	}
	settings, err = acc.readAccountSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second := settings.FindStorageBackend(secondID)
	secondCreds, err := acc.StorageBackends().ReadStorageCredentials(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if oauth.Polls() != polls ||
		secondCreds.GetGdriveRefreshToken() != oauth.RefreshToken() ||
		secondCreds.GetGdriveClientId() != oauthClient.ClientID ||
		secondCreds.GetGdriveClientSecret() != oauthClient.ClientSecret {
		t.Fatal("the second backend did not reuse the sign-in")
	}
	if second.GetCredential().GetNestedSharedObjectId() == backend.GetCredential().GetNestedSharedObjectId() {
		t.Fatal("the second backend shares the first backend's Secret")
	}
	if second.GetGdrive().GetAccountLabel() != "me@example.com" || len(drive.Lookup("Spacewave 2")) != 1 {
		t.Fatalf("second backend = %v", second.GetGdrive())
	}

	// Revoking the sign-in turns the check into a request to sign in again.
	oauth.Revoke()
	result, err := acc.StorageBackends().CheckStorageBackend(ctx, backendID)
	if err != nil {
		t.Fatal(err)
	}
	if result.GetOutcome() != block_store_s3.CheckOutcome_CHECK_OUTCOME_CREDENTIALS_REJECTED ||
		!strings.Contains(result.GetDetail(), "sign in again") {
		t.Fatalf("check after revoke = %v", result)
	}
	refreshes := oauth.Refreshes()
	failed, err := tkr.openBackendStore(ctx, backend)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := failed.store.GetBlock(ctx, ref); !errors.Is(err, block_store_gdrive.ErrSignInAgain) {
		t.Fatalf("read after revoke = %v", err)
	}
	failed.store.Close()
	if oauth.Refreshes() != refreshes {
		t.Fatalf("%d refreshes after the refusal, want none", oauth.Refreshes()-refreshes)
	}

	// No log line holds the refresh token or an access token.
	lines := logs.joined()
	if lines == "" {
		t.Fatal("the account logged nothing to check")
	}
	for _, secret := range append(oauth.IssuedAccessTokens(), oauth.RefreshToken()) {
		if strings.Contains(lines, secret) {
			t.Fatalf("a log line holds a token: %s", lines)
		}
	}
}
