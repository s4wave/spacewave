package block_store_gdrive

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
)

// useTestOAuth configures a test OAuth client against a fake OAuth server
// and the fake Drive until the test ends.
func useTestOAuth(t *testing.T, drive *gdrivetest.Server) *gdrivetest.OAuthServer {
	// Set the build's client to a test client.
	t.Helper()
	prevID, prevSecret := OAuthClientID, OAuthClientSecret
	OAuthClientID, OAuthClientSecret = "test-client.apps.googleusercontent.com", "test-client-secret"
	t.Cleanup(func() { OAuthClientID, OAuthClientSecret = prevID, prevSecret })

	// Point the endpoints at the fakes.
	oauth := gdrivetest.NewOAuth(t, OAuthClientID, OAuthClientSecret)
	t.Cleanup(SetEndpoints(Endpoints{DeviceAuthURL: oauth.DeviceAuthURL(), TokenURL: oauth.TokenURL(), API: drive.URL()}))
	return oauth
}

// recordWaits returns a DeviceFlow wait that records each interval instead
// of sleeping.
func recordWaits(waits *[]time.Duration) func(context.Context, time.Duration) error {
	return func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return nil
	}
}

// TestDeviceFlowSlowDown polls at Google's interval, lengthens it by five
// seconds on each slow_down, and returns the refresh token once approved.
func TestDeviceFlowSlowDown(t *testing.T) {
	// Answer two slow_downs and one pending poll before approving.
	oauth := useTestOAuth(t, gdrivetest.New(t))
	oauth.SetSignIn(1, 2, gdrivetest.OutcomeApprove)
	flow, err := NewDeviceFlow()
	if err != nil {
		t.Fatal(err)
	}
	var waits []time.Duration
	flow.Wait = recordWaits(&waits)

	// Start the sign-in and check the codes shown to the user.
	code, err := flow.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if code.UserCode != gdrivetest.UserCode || code.VerificationURL != gdrivetest.VerificationURL || code.Interval != time.Second {
		t.Fatalf("device code = %+v", code)
	}

	// Poll to approval and check the intervals waited.
	tok, err := flow.Poll(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	if tok.RefreshToken != oauth.RefreshToken() {
		t.Fatal("sign-in returned another refresh token")
	}
	want := []time.Duration{time.Second, 6 * time.Second, 11 * time.Second, 11 * time.Second}
	if !slices.Equal(waits, want) || oauth.Polls() != 4 {
		t.Fatalf("waited %v over %d polls, want %v", waits, oauth.Polls(), want)
	}
}

// TestDeviceFlowOutcomes returns the named errors of a denied and an expired
// sign-in.
func TestDeviceFlowOutcomes(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		want    error
	}{
		{gdrivetest.OutcomeDeny, ErrAccessDenied},
		{gdrivetest.OutcomeExpire, ErrDeviceCodeExpired},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			// Reach the outcome after one pending poll.
			oauth := useTestOAuth(t, gdrivetest.New(t))
			oauth.SetSignIn(1, 0, tc.outcome)
			flow, err := NewDeviceFlow()
			if err != nil {
				t.Fatal(err)
			}
			var waits []time.Duration
			flow.Wait = recordWaits(&waits)

			// Poll to the outcome.
			code, err := flow.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := flow.Poll(t.Context(), code); !errors.Is(err, tc.want) {
				t.Fatalf("poll = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestOAuthNotConfigured refuses a sign-in and a token source when the build
// sets no OAuth client.
func TestOAuthNotConfigured(t *testing.T) {
	// Clear the build's client.
	prevID, prevSecret := OAuthClientID, OAuthClientSecret
	OAuthClientID, OAuthClientSecret = "", ""
	t.Cleanup(func() { OAuthClientID, OAuthClientSecret = prevID, prevSecret })

	// Refuse both with the named error.
	if _, err := NewDeviceFlow(); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("device flow = %v", err)
	}
	if _, err := NewSignedInClient("folder", "token"); !errors.Is(err, ErrOAuthNotConfigured) {
		t.Fatalf("signed-in client = %v", err)
	}
}

// TestSignedInClientFolders creates the root folder once with a refreshed
// access token, checks it, and refuses a missing folder and a file.
func TestSignedInClientFolders(t *testing.T) {
	// Require the access tokens the fake OAuth server issued.
	ctx := t.Context()
	drive := gdrivetest.New(t)
	oauth := useTestOAuth(t, drive)
	drive.RequireBearer(oauth.ValidAccessToken)

	// Create the root folder in My Drive, then find it again.
	top, err := NewSignedInClient(MyDriveFolderID, oauth.RefreshToken())
	if err != nil {
		t.Fatal(err)
	}
	id, err := top.EnsureFolder(ctx, MyDriveFolderID, "Spacewave")
	if err != nil {
		t.Fatal(err)
	}
	again, err := top.EnsureFolder(ctx, MyDriveFolderID, "Spacewave")
	if err != nil || again != id || len(drive.Lookup("Spacewave")) != 1 {
		t.Fatalf("second ensure = %q, %v; folders %v", again, err, drive.Lookup("Spacewave"))
	}

	// Check the folder, and refuse a file and a missing id.
	for _, tc := range []struct {
		id string
		ok bool
	}{
		{id, true},
		{drive.AddFile(id, "file", []byte("x"), nil), false},
		{"missing", false},
	} {
		c, err := NewSignedInClient(tc.id, oauth.RefreshToken())
		if err != nil {
			t.Fatal(err)
		}
		if err := c.CheckRoot(ctx); (err == nil) != tc.ok {
			t.Fatalf("check %s = %v", tc.id, err)
		}
	}
	if oauth.Refreshes() == 0 {
		t.Fatal("the clients never refreshed an access token")
	}
}

// TestSignedInClientRevoked drops the access token Drive refuses after the
// user revokes the app, so the next call asks for a new sign-in at once.
func TestSignedInClientRevoked(t *testing.T) {
	// Read the root folder with a fresh sign-in.
	ctx := t.Context()
	drive := gdrivetest.New(t)
	oauth := useTestOAuth(t, drive)
	drive.RequireBearer(oauth.ValidAccessToken)
	c, err := NewSignedInClient(MyDriveFolderID, oauth.RefreshToken())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckRoot(ctx); err != nil {
		t.Fatal(err)
	}

	// Revoke the sign-in: the cached access token gets a 401, and its
	// refresh the refusal.
	oauth.Revoke()
	if err := c.CheckRoot(ctx); !errors.Is(err, ErrSignInAgain) {
		t.Fatalf("check after revoke = %v", err)
	}
	if oauth.Refreshes() != 2 {
		t.Fatalf("%d refreshes, want 2", oauth.Refreshes())
	}
}

// TestTokenSourceSignInAgain returns ErrSignInAgain once Google refuses the
// refresh token, and never calls Google again for it.
func TestTokenSourceSignInAgain(t *testing.T) {
	// Revoke the refresh token before its first refresh.
	oauth := useTestOAuth(t, gdrivetest.New(t))
	oauth.Revoke()
	ts, err := NewTokenSource(oauth.RefreshToken())
	if err != nil {
		t.Fatal(err)
	}

	// The refusal names a new sign-in.
	if _, err := ts.Token(t.Context()); !errors.Is(err, ErrSignInAgain) {
		t.Fatalf("token = %v", err)
	}
	if oauth.Refreshes() != 1 {
		t.Fatalf("%d refreshes, want 1", oauth.Refreshes())
	}

	// Later tokens of it, from any source, fail without a call.
	again, err := NewTokenSource(oauth.RefreshToken())
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []*TokenSource{ts, again} {
		if _, err := src.Token(t.Context()); !errors.Is(err, ErrSignInAgain) {
			t.Fatalf("token = %v", err)
		}
	}
	if oauth.Refreshes() != 1 {
		t.Fatalf("%d refreshes after the refusal, want 1", oauth.Refreshes())
	}
}
