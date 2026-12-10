package gdrivetest

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/fastjson"
)

// The outcomes a device sign-in reaches once its pending polls are spent.
const (
	// OutcomeApprove grants the sign-in its tokens.
	OutcomeApprove = "approve"
	// OutcomeDeny answers access_denied.
	OutcomeDeny = "access_denied"
	// OutcomeExpire answers expired_token.
	OutcomeExpire = "expired_token"
)

// OAuthServer is a fake Google OAuth server for the device authorization
// grant and refresh token exchanges. Each device sign-in answers
// authorization_pending until its pending polls are spent, then reaches its
// outcome. It issues one refresh token, and a new access token on each
// refresh.
type OAuthServer struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// clientID and clientSecret are the client the server accepts.
	clientID, clientSecret string
	// interval is the poll interval in seconds the sign-in answers.
	interval int
	// pending is the polls left that answer authorization_pending.
	pending int
	// slowDowns is the polls left that answer slow_down first.
	slowDowns int
	// outcome is the sign-in's outcome once its pending polls are spent.
	outcome string
	// refreshToken is the refresh token the server issues.
	refreshToken string
	// accessTokens holds the access tokens issued and not revoked.
	accessTokens map[string]bool
	// issued counts the access tokens issued.
	issued int
	// revoked refuses the refresh token with invalid_grant.
	revoked bool
	// polls and refreshes count the device polls and refresh exchanges.
	polls, refreshes int
	srv              *httptest.Server
}

// oauthServers numbers the fake OAuth servers, so each issues its own
// refresh token.
var oauthServers atomic.Int64

// NewOAuth serves a fake OAuth server for the client until the test ends.
// Its sign-in approves after one pending poll at a one second interval.
func NewOAuth(t testing.TB, clientID, clientSecret string) *OAuthServer {
	// Give the server its own refresh token and the default sign-in.
	t.Helper()
	s := &OAuthServer{
		clientID:     clientID,
		clientSecret: clientSecret,
		interval:     1,
		pending:      1,
		outcome:      OutcomeApprove,
		refreshToken: "1//refresh-" + strconv.FormatInt(oauthServers.Add(1), 10) + "-secretvalue",
		accessTokens: make(map[string]bool),
	}

	// Serve it until the test ends.
	s.srv = httptest.NewServer(s)
	t.Cleanup(s.srv.Close)
	return s
}

// DeviceAuthURL returns the device sign-in endpoint.
func (s *OAuthServer) DeviceAuthURL() string {
	return s.srv.URL + "/device/code"
}

// TokenURL returns the token endpoint.
func (s *OAuthServer) TokenURL() string {
	return s.srv.URL + "/token"
}

// VerificationURL is the page the sign-in sends the user to.
const VerificationURL = "https://www.google.com/device"

// UserCode is the code the sign-in shows the user.
const UserCode = "GQVQ-JKEC"

// SetSignIn sets the sign-in's pending polls, the slow_down answers before
// them, and its outcome.
func (s *OAuthServer) SetSignIn(pending, slowDowns int, outcome string) {
	s.mtx.Lock()
	s.pending, s.slowDowns, s.outcome = pending, slowDowns, outcome
	s.mtx.Unlock()
}

// RefreshToken returns the refresh token the server issues.
func (s *OAuthServer) RefreshToken() string {
	return s.refreshToken
}

// IssuedAccessTokens returns every access token issued.
func (s *OAuthServer) IssuedAccessTokens() []string {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return issuedTokens(s.issued)
}

// issuedTokens returns the first n access tokens.
func issuedTokens(n int) []string {
	// Name each token in issue order.
	out := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, accessToken(i))
	}
	return out
}

// Revoke refuses the refresh token and its access tokens from now on, as
// when the user removes the app's access.
func (s *OAuthServer) Revoke() {
	s.mtx.Lock()
	s.revoked = true
	clear(s.accessTokens)
	s.mtx.Unlock()
}

// ValidAccessToken reports whether tok is an issued access token not
// revoked, for Server.RequireBearer.
func (s *OAuthServer) ValidAccessToken(tok string) bool {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.accessTokens[tok]
}

// Polls returns the device polls received.
func (s *OAuthServer) Polls() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.polls
}

// Refreshes returns the refresh token exchanges received.
func (s *OAuthServer) Refreshes() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.refreshes
}

// accessToken names the nth access token.
func accessToken(n int) string {
	return "ya29.access-" + strconv.Itoa(n)
}

// ServeHTTP answers the device code and token endpoints.
func (s *OAuthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Require a form from the known client.
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if r.PostForm.Get("client_id") != s.clientID {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}

	// Route by endpoint and grant type.
	switch {
	case r.URL.Path == "/device/code":
		s.serveDeviceCode(w, r)
	case r.URL.Path == "/token" && r.PostForm.Get("client_secret") != s.clientSecret:
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client")
	case r.URL.Path == "/token" && r.PostForm.Get("grant_type") == "urn:ietf:params:oauth:grant-type:device_code":
		s.serveDevicePoll(w)
	case r.URL.Path == "/token" && r.PostForm.Get("grant_type") == "refresh_token":
		s.serveRefresh(w, r.PostForm.Get("refresh_token"))
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

// serveDeviceCode starts a sign-in, answering with Google's field names.
func (s *OAuthServer) serveDeviceCode(w http.ResponseWriter, r *http.Request) {
	// Require the drive.file scope.
	if r.PostForm.Get("scope") != "https://www.googleapis.com/auth/drive.file" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope")
		return
	}

	// Read the poll interval the sign-in answers.
	s.mtx.Lock()
	interval := s.interval
	s.mtx.Unlock()

	// Answer the codes, the interval and the expiry.
	var a fastjson.Arena
	o := a.NewObject()
	o.Set("device_code", a.NewString("device-code-1"))
	o.Set("user_code", a.NewString(UserCode))
	o.Set("verification_url", a.NewString(VerificationURL))
	o.Set("expires_in", a.NewNumberInt(1800))
	o.Set("interval", a.NewNumberInt(interval))
	writeValue(w, http.StatusOK, o)
}

// serveDevicePoll answers one device code poll.
func (s *OAuthServer) serveDevicePoll(w http.ResponseWriter) {
	// Answer slow_down, then pending, then the outcome.
	s.mtx.Lock()
	s.polls++
	var errCode string
	switch {
	case s.slowDowns > 0:
		s.slowDowns--
		errCode = "slow_down"
	case s.pending > 0:
		s.pending--
		errCode = "authorization_pending"
	case s.outcome != OutcomeApprove:
		errCode = s.outcome
	}
	s.mtx.Unlock()
	if errCode != "" {
		writeOAuthError(w, http.StatusPreconditionRequired, errCode)
		return
	}

	// Grant the refresh token and a new access token.
	s.writeToken(w, true)
}

// serveRefresh answers one refresh token exchange.
func (s *OAuthServer) serveRefresh(w http.ResponseWriter, refreshToken string) {
	// Refuse a revoked or unknown refresh token.
	s.mtx.Lock()
	s.refreshes++
	refused := s.revoked || refreshToken != s.refreshToken
	s.mtx.Unlock()
	if refused {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}

	// Grant a new access token.
	s.writeToken(w, false)
}

// writeToken issues a new access token, with the refresh token when
// withRefresh is set.
func (s *OAuthServer) writeToken(w http.ResponseWriter, withRefresh bool) {
	// Issue the access token.
	s.mtx.Lock()
	s.issued++
	tok := accessToken(s.issued)
	s.accessTokens[tok] = true
	s.mtx.Unlock()

	// Answer it as Google does.
	var a fastjson.Arena
	o := a.NewObject()
	o.Set("access_token", a.NewString(tok))
	o.Set("expires_in", a.NewNumberInt(3599))
	o.Set("scope", a.NewString("https://www.googleapis.com/auth/drive.file"))
	o.Set("token_type", a.NewString("Bearer"))
	if withRefresh {
		o.Set("refresh_token", a.NewString(s.refreshToken))
	}
	writeValue(w, http.StatusOK, o)
}

// writeOAuthError writes an OAuth error answer.
func writeOAuthError(w http.ResponseWriter, status int, code string) {
	// Answer the code as Google's error and its description.
	var a fastjson.Arena
	o := a.NewObject()
	o.Set("error", a.NewString(code))
	o.Set("error_description", a.NewString(code))
	writeValue(w, status, o)
}
