//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// cliTestOAuthClient is the OAuth client used by CLI tests in this package.
var cliTestOAuthClient = block_store_gdrive.OAuthClient{
	ClientID:     "cli-test.apps.googleusercontent.com",
	ClientSecret: "cli-test-secret",
}

// useCLITestOAuth points the Google Drive OAuth and Drive endpoints at fake
// servers until the test ends.
func useCLITestOAuth(t *testing.T) *gdrivetest.OAuthServer {
	t.Helper()
	oauth := gdrivetest.NewOAuth(t, cliTestOAuthClient.ClientID, cliTestOAuthClient.ClientSecret)
	drive := gdrivetest.New(t)
	t.Cleanup(block_store_gdrive.SetEndpoints(block_store_gdrive.Endpoints{
		DeviceAuthURL: oauth.DeviceAuthURL(),
		TokenURL:      oauth.TokenURL(),
		API:           drive.URL(),
	}))
	return oauth
}

// newCLITestFlow returns a device flow of the test client that polls without
// sleeping.
func newCLITestFlow(t *testing.T) *block_store_gdrive.DeviceFlow {
	t.Helper()
	flow, err := block_store_gdrive.NewDeviceFlow(cliTestOAuthClient)
	if err != nil {
		t.Fatal(err)
	}
	flow.Wait = func(context.Context, time.Duration) error { return nil }
	return flow
}

// recordAdd returns session calls that record the submitted request and
// answer it with a saved backend id.
func recordAdd(got **s4wave_session.AddStorageBackendRequest, backends ...*account_settings.StorageBackend) gdriveAddCalls {
	return gdriveAddCalls{
		findBackend: func(_ context.Context, name string) (*account_settings.StorageBackend, error) {
			for _, backend := range backends {
				if backend.GetDisplayName() == name {
					return backend, nil
				}
			}
			return nil, errors.Errorf("no storage backend named %q", name)
		},
		addBackend: func(_ context.Context, req *s4wave_session.AddStorageBackendRequest) (*s4wave_session.AddStorageBackendResponse, error) {
			*got = req
			return &s4wave_session.AddStorageBackendResponse{StorageBackendId: "backend-1"}, nil
		},
	}
}

// assertNoTokens fails when out holds the refresh token or an access token
// the fake OAuth server issued.
func assertNoTokens(t *testing.T, out string, oauth *gdrivetest.OAuthServer) {
	t.Helper()
	for _, tok := range append(oauth.IssuedAccessTokens(), oauth.RefreshToken()) {
		if strings.Contains(out, tok) {
			t.Fatalf("output holds a token: %q", out)
		}
	}
}

// TestStorageAddGdriveSignIn prints the verification page and code, waits
// through a slow_down for the approval, and submits the refresh token only
// in the request, asking the daemon to create the default folder.
func TestStorageAddGdriveSignIn(t *testing.T) {
	// Approve the sign-in after a pending poll and a slow_down.
	oauth := useCLITestOAuth(t)
	oauth.SetSignIn(1, 1, gdrivetest.OutcomeApprove)
	args := &gdriveAddArgs{folderName: defaultGdriveFolder}

	// Run the command body with a recording session.
	var out bytes.Buffer
	var req *s4wave_session.AddStorageBackendRequest
	err := runStorageAddGdrive(t.Context(), &out, "text", "backups", args, newCLITestFlow(t), recordAdd(&req))
	if err != nil {
		t.Fatal(err)
	}

	// The output shows the page and code and the result, but no token.
	for _, want := range []string{gdrivetest.VerificationURL, gdrivetest.UserCode, "added backups: Google Drive folder Spacewave in My Drive"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output %q lacks %q", out.String(), want)
		}
	}
	assertNoTokens(t, out.String(), oauth)

	// The request carries the token and OAuth client and asks for the folder.
	if req.GetCredentials().GetGdriveRefreshToken() != oauth.RefreshToken() {
		t.Fatal("the request lacks the refresh token")
	}
	if req.GetCredentials().GetGdriveClientId() != cliTestOAuthClient.ClientID ||
		req.GetCredentials().GetGdriveClientSecret() != cliTestOAuthClient.ClientSecret {
		t.Fatalf("credentials = %v", req.GetCredentials())
	}
	if req.GetGdriveCreateFolder() != defaultGdriveFolder || req.GetGdrive().GetRootFolderId() != "" || req.GetDisplayName() != "backups" {
		t.Fatalf("request = %v", req.GetGdrive())
	}
	if oauth.Polls() != 3 {
		t.Fatalf("%d polls, want 3", oauth.Polls())
	}
}

// TestStorageAddGdriveRefused ends a denied or expired sign-in with its
// message and adds nothing.
func TestStorageAddGdriveRefused(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		want    string
	}{
		{gdrivetest.OutcomeDeny, "google drive sign-in was denied: nothing was added"},
		{gdrivetest.OutcomeExpire, "google drive sign-in code expired before it was approved: run the command again"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			// Reach the outcome after a pending poll.
			oauth := useCLITestOAuth(t)
			oauth.SetSignIn(1, 0, tc.outcome)

			// The command fails with the outcome's message and submits nothing.
			var out bytes.Buffer
			var req *s4wave_session.AddStorageBackendRequest
			args := &gdriveAddArgs{folderName: defaultGdriveFolder}
			err := runStorageAddGdrive(t.Context(), &out, "text", "backups", args, newCLITestFlow(t), recordAdd(&req))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if req != nil {
				t.Fatal("a refused sign-in submitted a backend")
			}
			assertNoTokens(t, out.String(), oauth)
		})
	}
}

// TestStorageAddGdriveReuse copies a saved Drive backend's sign-in without a
// new device sign-in, and refuses a backend that is not a Drive backend.
func TestStorageAddGdriveReuse(t *testing.T) {
	// Save one Drive and one bucket backend.
	oauth := useCLITestOAuth(t)
	drive := &account_settings.StorageBackend{
		Id:          "drive-1",
		DisplayName: "first",
		Gdrive:      &account_settings.GdriveLocation{RootFolderId: "folder-1"},
	}
	bucket := &account_settings.StorageBackend{
		Id:          "bucket-1",
		DisplayName: "bucket",
		S3:          &account_settings.S3Location{Endpoint: "s3.example.com", Bucket: "b"},
	}

	// Reuse the Drive backend's sign-in for a named folder.
	var out bytes.Buffer
	var req *s4wave_session.AddStorageBackendRequest
	args := &gdriveAddArgs{folderID: "folder-2", reuse: "first"}
	if err := runStorageAddGdrive(t.Context(), &out, "text", "second", args, nil, recordAdd(&req, drive, bucket)); err != nil {
		t.Fatal(err)
	}
	if req.GetReuseCredentialBackendId() != "drive-1" || req.GetCredentials().GetGdriveRefreshToken() != "" || req.GetGdrive().GetRootFolderId() != "folder-2" {
		t.Fatalf("request = %v", req)
	}
	if oauth.Polls() != 0 || strings.Contains(out.String(), gdrivetest.UserCode) {
		t.Fatalf("reuse signed in again: %q", out.String())
	}

	// Refuse to reuse a bucket backend.
	args.reuse, req = "bucket", nil
	err := runStorageAddGdrive(t.Context(), &out, "text", "third", args, nil, recordAdd(&req, drive, bucket))
	if err == nil || req != nil {
		t.Fatalf("reuse of a bucket = %v", err)
	}
}

// TestStorageAddGdriveNotConfigured reports missing OAuth client credentials
// before contacting the daemon when run non-interactively.
func TestStorageAddGdriveNotConfigured(t *testing.T) {
	// Ensure env vars are empty so the command cannot resolve an OAuth client.
	t.Setenv(gdriveClientIDEnv, "")
	t.Setenv(gdriveClientSecretEnv, "")

	// Run storage add gdrive with a state path no daemon serves.
	statePath := t.TempDir()
	var sessionIdx uint
	app := &cli.App{Name: "spacewave", Commands: []*cli.Command{newStorageAddGdriveCommand(&statePath, &sessionIdx)}}
	err := app.Run([]string{"spacewave", "gdrive", "backups"})
	if !errors.Is(err, block_store_gdrive.ErrOAuthNotConfigured) {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(err.Error(), "--client-id") {
		t.Fatalf("message = %q", err.Error())
	}
}

// TestStorageWizardGdriveWalkthrough steps through the Google Drive TUI wizard
// preset, verifies the setup guide is rendered, masks the client secret, and
// builds the validated Google Drive result.
func TestStorageWizardGdriveWalkthrough(t *testing.T) {
	// Select the Google Drive preset in a fresh wizard state.
	t.Setenv(gdriveClientIDEnv, "")
	t.Setenv(gdriveClientSecretEnv, "")
	st := newStorageWizardState()
	gdriveIdx := -1
	for i, p := range wizardPresets {
		if p.id == "gdrive" {
			gdriveIdx = i
			break
		}
	}
	if gdriveIdx < 0 {
		t.Fatal("google drive preset missing from wizardPresets")
	}
	st.presetIdx = gdriveIdx

	// Advance from preset selection into the Google Cloud setup guide.
	if done := st.goNext(); done || st.step != stepGdriveGuide {
		t.Fatalf("after preset: done=%v step=%v", done, st.step)
	}
	guide := strings.Join(buildWizardLines(st), "\n")
	for _, want := range []string{"console.cloud.google.com", "TVs and Limited Input devices"} {
		if !strings.Contains(guide, want) {
			t.Fatalf("guide missing %q: %s", want, guide)
		}
	}

	// Step through Client ID, masked Client Secret, folder, name, label, and review.
	st.goNext()
	st.setActiveText(cliTestOAuthClient.ClientID)
	st.goNext()
	st.setActiveText(cliTestOAuthClient.ClientSecret)
	secretScreen := strings.Join(buildWizardLines(st), "\n")
	if strings.Contains(secretScreen, cliTestOAuthClient.ClientSecret) {
		t.Fatal("client secret appeared unmasked on screen")
	}
	st.goNext()
	st.goNext()
	st.goNext()
	st.setActiveText("me@example.com")
	if done := st.goNext(); done || st.step != stepConfirm {
		t.Fatalf("before confirm: done=%v step=%v", done, st.step)
	}
	confirmScreen := strings.Join(buildWizardLines(st), "\n")
	if strings.Contains(confirmScreen, cliTestOAuthClient.ClientSecret) {
		t.Fatal("client secret appeared unmasked on review screen")
	}
	if done := st.goNext(); !done {
		t.Fatalf("confirm did not finish: err=%q", st.errMsg)
	}
	res, err := st.buildResult()
	if err != nil {
		t.Fatal(err)
	}
	if !res.isGdrive || res.name != "gdrive" || res.gdriveArgs.folderName != defaultGdriveFolder ||
		res.gdriveClient != cliTestOAuthClient || res.gdriveArgs.accountLabel != "me@example.com" {
		t.Fatalf("result = %+v, args = %+v", res, res.gdriveArgs)
	}
}
