package block_store_gdrive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	"golang.org/x/oauth2"
)

// OAuthClientID and OAuthClientSecret identify the Aperture Google Drive
// OAuth client, a client of the "TVs and Limited Input devices" type. A build
// sets them with -ldflags, such as:
//
//	-X github.com/s4wave/spacewave/db/block/store/gdrive.OAuthClientID=...
//	-X github.com/s4wave/spacewave/db/block/store/gdrive.OAuthClientSecret=...
//
// Google treats the secret of an installed-app client as public, so the build
// may carry it. A build that sets neither cannot sign in to Google Drive.
var (
	OAuthClientID     string
	OAuthClientSecret string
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
	// ErrOAuthNotConfigured is returned when the build sets no Google Drive
	// OAuth client.
	ErrOAuthNotConfigured = errors.New("the Aperture Google Drive OAuth client is not yet configured in this build")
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

// OAuthConfig returns the OAuth client of the build at the current
// endpoints, or ErrOAuthNotConfigured.
func OAuthConfig() (*oauth2.Config, error) {
	// Refuse a build without the client.
	if OAuthClientID == "" || OAuthClientSecret == "" {
		return nil, ErrOAuthNotConfigured
	}

	// Build the client at the current endpoints.
	ep := CurrentEndpoints()
	return &oauth2.Config{
		ClientID:     OAuthClientID,
		ClientSecret: OAuthClientSecret,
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

// DeviceCode is a device sign-in waiting for the user's approval.
type DeviceCode struct {
	// UserCode is the code the user enters at VerificationURL.
	UserCode string
	// VerificationURL is the page where the user enters UserCode.
	VerificationURL string
	// Interval is the least time between two polls.
	Interval time.Duration
	// Expiry is when the codes expire, zero when unknown.
	Expiry time.Time
	// deviceCode is the code the polls exchange.
	deviceCode string
}

// DeviceFlow signs in to Google Drive with the OAuth device authorization
// grant: it shows the user a code to enter at a URL, then polls until the
// user approves or denies it or the code expires.
type DeviceFlow struct {
	// Config is the OAuth client.
	Config *oauth2.Config
	// HTTPClient sends the calls. Nil uses a client with a timeout.
	HTTPClient *http.Client
	// Wait sleeps d before a poll. Nil waits on a timer.
	Wait func(ctx context.Context, d time.Duration) error
}

// NewDeviceFlow builds a device sign-in with the build's OAuth client, or
// returns ErrOAuthNotConfigured.
func NewDeviceFlow() (*DeviceFlow, error) {
	cfg, err := OAuthConfig()
	if err != nil {
		return nil, err
	}
	return &DeviceFlow{Config: cfg}, nil
}

// Start requests the device and user codes.
func (f *DeviceFlow) Start(ctx context.Context) (*DeviceCode, error) {
	// Request the codes with the drive.file scope.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, f.httpClient())
	da, err := f.Config.DeviceAuth(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "start google drive sign-in")
	}
	if da.DeviceCode == "" || da.UserCode == "" || da.VerificationURI == "" {
		return nil, errors.New("google answered the sign-in without its codes")
	}

	// Default the poll interval as RFC 8628 requires.
	interval := time.Duration(da.Interval) * time.Second
	if interval <= 0 {
		interval = defaultPollInterval
	}
	return &DeviceCode{
		UserCode:        da.UserCode,
		VerificationURL: da.VerificationURI,
		Interval:        interval,
		Expiry:          da.Expiry,
		deviceCode:      da.DeviceCode,
	}, nil
}

// Poll waits for the user to approve the sign-in and returns its token,
// which holds the refresh token. It polls at the code's interval and adds
// slowDownStep after each slow_down answer. It returns ErrAccessDenied when
// the user denies the sign-in and ErrDeviceCodeExpired when the code expires.
func (f *DeviceFlow) Poll(ctx context.Context, code *DeviceCode) (*oauth2.Token, error) {
	interval := code.Interval
	for {
		// Wait out the interval, then exchange the device code.
		if err := f.wait(ctx, interval); err != nil {
			return nil, err
		}
		tok, errCode, err := f.exchange(ctx, code.deviceCode)

		// Return the token, or the outcome the error code names.
		switch errCode {
		case "":
			if err != nil {
				return nil, err
			}
			return tok, nil
		case "authorization_pending":
		case "slow_down":
			interval += slowDownStep
		case "access_denied":
			return nil, ErrAccessDenied
		case "expired_token":
			return nil, ErrDeviceCodeExpired
		default:
			return nil, errors.Errorf("google drive sign-in failed: %s", errCode)
		}

		// Give up once the code has expired without an answer naming it.
		if !code.Expiry.IsZero() && !time.Now().Before(code.Expiry) {
			return nil, ErrDeviceCodeExpired
		}
	}
}

// exchange sends one device code exchange. It returns the token, or the
// OAuth error code of a refusal, or an error for any other failure. Errors
// never carry the answer's body, which may hold a token.
func (f *DeviceFlow) exchange(ctx context.Context, deviceCode string) (*oauth2.Token, string, error) {
	// Post the device code with the client's credentials.
	form := url.Values{
		"client_id":     {f.Config.ClientID},
		"client_secret": {f.Config.ClientSecret},
		"device_code":   {deviceCode},
		"grant_type":    {deviceGrantType},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.Config.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := f.httpClient().Do(req)
	if err != nil {
		return nil, "", errors.Wrap(err, "poll google drive sign-in")
	}
	defer resp.Body.Close()

	// Parse the answer as a token or an OAuth error.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", errors.Wrap(err, "read google drive sign-in answer")
	}
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil, "", errors.Errorf("google answered the sign-in poll with http %d and no JSON", resp.StatusCode)
	}
	if errCode := string(v.GetStringBytes("error")); errCode != "" {
		return nil, errCode, nil
	}
	if resp.StatusCode >= 300 {
		return nil, "", errors.Errorf("google answered the sign-in poll with http %d", resp.StatusCode)
	}

	// Require the refresh token the backend keeps.
	tok := &oauth2.Token{
		AccessToken:  string(v.GetStringBytes("access_token")),
		RefreshToken: string(v.GetStringBytes("refresh_token")),
		TokenType:    string(v.GetStringBytes("token_type")),
	}
	if secs := v.GetInt64("expires_in"); secs > 0 {
		tok.Expiry = time.Now().Add(time.Duration(secs) * time.Second)
	}
	if tok.RefreshToken == "" {
		return nil, "", errors.New("google approved the sign-in without a refresh token")
	}
	return tok, "", nil
}

// httpClient returns the client of the flow's calls.
func (f *DeviceFlow) httpClient() *http.Client {
	if f.HTTPClient != nil {
		return f.HTTPClient
	}
	return oauthHTTPClient
}

// wait sleeps d before a poll, or returns when ctx ends.
func (f *DeviceFlow) wait(ctx context.Context, d time.Duration) error {
	if f.Wait != nil {
		return f.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	//gostyle:timer backoff
	case <-t.C:
		return nil
	}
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

// TokenSource returns the access tokens of one refresh token, refreshing
// them as they expire. Once Google refuses the refresh token with
// invalid_grant, every TokenSource of it returns ErrSignInAgain without
// calling Google.
type TokenSource struct {
	// key is the refresh token's credential key.
	key string
	// fresh builds a source that refreshes and caches the access token.
	fresh func() oauth2.TokenSource

	// mtx guards src and last. It is never held across a refresh.
	mtx sync.Mutex
	// src refreshes and caches the access token.
	src oauth2.TokenSource
	// last is the access token src returned last.
	last string
}

// NewTokenSource builds the access token source of a refresh token with the
// build's OAuth client.
func NewTokenSource(refreshToken string) (*TokenSource, error) {
	// Refuse an unconfigured build or a missing token.
	cfg, err := OAuthConfig()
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

// Key returns the credential key of the refresh token.
func (s *TokenSource) Key() string {
	return s.key
}

// Token returns a valid access token, refreshing it when it expired. It
// returns ErrSignInAgain when Google refuses the refresh token.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	// Stop at a token Google already refused.
	if _, refused := refusedTokens.Load(s.key); refused {
		return "", ErrSignInAgain
	}

	// Refresh, remembering a refusal for every source of the token.
	s.mtx.Lock()
	src := s.src
	s.mtx.Unlock()
	tok, err := src.Token()
	if err != nil {
		if IsInvalidGrant(err) {
			refusedTokens.Store(s.key, struct{}{})
			return "", ErrSignInAgain
		}
		return "", errors.Wrap(err, "refresh google drive access token")
	}

	// Remember the access token, so Unauthorized can drop it.
	s.mtx.Lock()
	if s.src == src {
		s.last = tok.AccessToken
	}
	s.mtx.Unlock()
	return tok.AccessToken, nil
}

// Unauthorized drops the cached access token after Drive refused it, as after
// the user revoked the app's access, so the next Token refreshes it and
// learns whether Google still accepts the refresh token.
func (s *TokenSource) Unauthorized(accessToken string) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.last == accessToken {
		s.src, s.last = s.fresh(), ""
	}
}

// IsInvalidGrant reports whether err is Google's refusal of a refresh token.
func IsInvalidGrant(err error) bool {
	var re *oauth2.RetrieveError
	return errors.As(err, &re) && re.ErrorCode == "invalid_grant"
}

// NewSignedInClient builds a client of the root folder that authorizes its
// calls with the refresh token through the build's OAuth client. Clients of
// one refresh token share one pacer.
func NewSignedInClient(rootFolderID, refreshToken string) (*Client, error) {
	ts, err := NewTokenSource(refreshToken)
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
