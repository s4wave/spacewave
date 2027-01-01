package block_store_gdrive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// Scope is the OAuth scope a sign-in requests: the files the app created.
const Scope = "https://www.googleapis.com/auth/drive.file"

// deviceGrantType is the grant type of a device code exchange.
const deviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

// defaultPollInterval is the device flow poll interval when Google names none.
const defaultPollInterval = 5 * time.Second

// slowDownStep is how much a slow_down answer lengthens the poll interval.
const slowDownStep = 5 * time.Second

// oauthTimeout bounds one call to the Google OAuth endpoints.
const oauthTimeout = 30 * time.Second

var (
	// ErrOAuthNotConfigured is returned when no Google Drive OAuth client ID
	// and client secret were provided.
	ErrOAuthNotConfigured = errors.New("google drive OAuth client ID and client secret are required")
	// ErrAccessDenied is returned when the user denies the device sign-in.
	ErrAccessDenied = errors.New("google drive sign-in was denied")
	// ErrDeviceCodeExpired is returned when the device sign-in code expires
	// before the user approves it.
	ErrDeviceCodeExpired = errors.New("google drive sign-in code expired before it was approved")
	// ErrSignInAgain is returned when Google refuses the refresh token, as
	// after the user revokes the app's access or the token expires. The
	// backend needs a new sign-in; retrying the token never succeeds.
	ErrSignInAgain = errors.New("google drive sign-in expired or was revoked: sign in again")
)

// Endpoints are the Google URLs a sign-in and a Drive client call.
type Endpoints struct {
	// DeviceAuthURL starts a device sign-in.
	DeviceAuthURL string
	// TokenURL exchanges device codes and refresh tokens for tokens.
	TokenURL string
	// API is the Drive API base URL.
	API string
}

// DefaultEndpoints are Google's production endpoints.
var DefaultEndpoints = Endpoints{ // #nosec G101 -- public endpoint URLs, not credentials.
	DeviceAuthURL: "https://oauth2.googleapis.com/device/code",
	TokenURL:      "https://oauth2.googleapis.com/token",
	API:           DefaultEndpoint,
}

// endpoints overrides DefaultEndpoints when set.
var endpoints atomic.Pointer[Endpoints]

// CurrentEndpoints returns the endpoints sign-ins and Drive clients call.
func CurrentEndpoints() Endpoints {
	if e := endpoints.Load(); e != nil {
		return *e
	}
	return DefaultEndpoints
}

// SetEndpoints points the sign-ins and Drive clients built after the call at
// e, as a test does with fake servers, and returns a function that restores
// the previous endpoints.
func SetEndpoints(e Endpoints) (restore func()) {
	prev := endpoints.Swap(&e)
	return func() { endpoints.Store(prev) }
}

// OAuthConfig returns the OAuth client config for client at the current
// endpoints, or ErrOAuthNotConfigured when either field is empty.
func OAuthConfig(client OAuthClient) (*oauth2.Config, error) {
	// Refuse an incomplete OAuth client.
	if client.ClientID == "" || client.ClientSecret == "" {
		return nil, ErrOAuthNotConfigured
	}

	// Build the client at the current endpoints.
	ep := CurrentEndpoints()
	return &oauth2.Config{
		ClientID:     client.ClientID,
		ClientSecret: client.ClientSecret,
		Scopes:       []string{Scope},
		Endpoint: oauth2.Endpoint{
			DeviceAuthURL: ep.DeviceAuthURL,
			TokenURL:      ep.TokenURL,
			AuthStyle:     oauth2.AuthStyleInParams,
		},
	}, nil
}

// oauthHTTPClient is the client of the OAuth calls.
var oauthHTTPClient = &http.Client{Timeout: oauthTimeout}

// NewDeviceFlow builds a device sign-in with client, or returns
// ErrOAuthNotConfigured.
func NewDeviceFlow(client OAuthClient) (*DeviceFlow, error) {
	cfg, err := OAuthConfig(client)
	if err != nil {
		return nil, err
	}
	return &DeviceFlow{Config: cfg}, nil
}

// refusedTokens holds the credential keys of the refresh tokens Google
// refused, so no token source of one calls Google again in this process.
var refusedTokens sync.Map

// CredentialKey returns a stable name of a refresh token that does not
// reveal it, for pacing and for remembering a refused token.
func CredentialKey(refreshToken string) string {
	sum := sha256.Sum256([]byte(refreshToken))
	return "gdrive-" + hex.EncodeToString(sum[:12])
}

// NewTokenSource builds the access token source of a refresh token with client.
func NewTokenSource(client OAuthClient, refreshToken string) (*TokenSource, error) {
	// Refuse an incomplete OAuth client or a missing token.
	cfg, err := OAuthConfig(client)
	if err != nil {
		return nil, err
	}
	if refreshToken == "" {
		return nil, errors.Wrap(ErrSignInAgain, "no google drive refresh token")
	}

	// Refresh through the OAuth client, caching each access token.
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, oauthHTTPClient)
	fresh := func() oauth2.TokenSource {
		return cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken})
	}
	return &TokenSource{key: CredentialKey(refreshToken), fresh: fresh, src: fresh()}, nil
}

// IsInvalidGrant reports whether err is Google's refusal of a refresh token.
func IsInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_grant"
}

// NewSignedInClient builds a client of the root folder that authorizes its
// calls with the refresh token through client. Clients of one refresh token
// share one pacer.
func NewSignedInClient(rootFolderID string, client OAuthClient, refreshToken string) (*Client, error) {
	ts, err := NewTokenSource(client, refreshToken)
	if err != nil {
		return nil, err
	}
	return NewClient(Config{
		RootFolderID: rootFolderID,
		Credential:   ts.Key(),
		Token:        ts.Token,
		Unauthorized: ts.Unauthorized,
		Endpoint:     CurrentEndpoints().API,
	})
}
