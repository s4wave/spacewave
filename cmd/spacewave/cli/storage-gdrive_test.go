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

// useCLITestOAuth configures a test Google Drive OAuth client against a fake
// OAuth server and a fake Drive until the test ends.
func useCLITestOAuth(t *testing.T) *gdrivetest.OAuthServer {
	// Set the build's client to a test client.
	t.Helper()
	prevID, prevSecret := block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret
	block_store_gdrive.OAuthClientID = "cli-test.apps.googleusercontent.com"
	block_store_gdrive.OAuthClientSecret = "cli-test-secret"
	t.Cleanup(func() {
		block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret = prevID, prevSecret
	})

	// Point the endpoints at the fakes.
	oauth := gdrivetest.NewOAuth(t, block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret)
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
	flow, err := block_store_gdrive.NewDeviceFlow()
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

	// The request carries the token and asks for the folder.
	if req.GetCredentials().GetGdriveRefreshToken() != oauth.RefreshToken() {
		t.Fatal("the request lacks the refresh token")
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

// TestStorageAddGdriveNotConfigured reports a build without the Google Drive
// OAuth client before it contacts the daemon.
func TestStorageAddGdriveNotConfigured(t *testing.T) {
	// Clear the build's client.
	prevID, prevSecret := block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret
	block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret = "", ""
	t.Cleanup(func() {
		block_store_gdrive.OAuthClientID, block_store_gdrive.OAuthClientSecret = prevID, prevSecret
	})

	// Run storage add gdrive with a state path no daemon serves.
	statePath := t.TempDir()
	var sessionIdx uint
	app := &cli.App{Name: "spacewave", Commands: []*cli.Command{newStorageAddGdriveCommand(&statePath, &sessionIdx)}}
	err := app.Run([]string{"spacewave", "gdrive", "backups"})
	if !errors.Is(err, block_store_gdrive.ErrOAuthNotConfigured) {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(err.Error(), "Aperture Google Drive OAuth client is not yet configured") {
		t.Fatalf("message = %q", err.Error())
	}
}
