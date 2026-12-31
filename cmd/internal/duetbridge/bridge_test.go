package duetbridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom/matrixtest"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

const (
	testAudience = "https://bridge.example.org/duet"
	testOrigin   = "https://bridge.example.org"
	testAdmin    = "@admin:example.org"
	testBot      = "@bot:example.org"
	testPeer     = "@peer:example.org"
	testPassword = "correct horse battery"
)

// testClock is a clock that a test moves.
type testClock struct {
	mtx sync.Mutex
	now time.Time
}

// Now returns the current test time.
func (c *testClock) Now() time.Time {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.now
}

// Add moves the clock forward.
func (c *testClock) Add(d time.Duration) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.now = c.now.Add(d)
}

// syncBuffer is a log that goroutines write and a test reads.
type syncBuffer struct {
	mtx sync.Mutex
	buf bytes.Buffer
}

// Write appends to the log.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.buf.Write(p)
}

// String returns the log so far.
func (b *syncBuffer) String() string {
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.buf.String()
}

// fixture is a bridge with its stand-in homeserver.
type fixture struct {
	t      *testing.T
	ctx    context.Context
	clock  *testClock
	matrix *matrixtest.Server
	conf   Config
	log    *syncBuffer
	bridge *Bridge
	stop   func()
}

// newFixture starts a homeserver and a bridge that is not running yet.
func newFixture(t *testing.T) *fixture {
	// Add the two accounts the bridge deals with.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m := matrixtest.NewServer(ctx)
	token := m.AddUser(testBot, "bot password", true)
	m.AddUser(testAdmin, testPassword, true)

	// Load the bridge.
	f := &fixture{
		t: t, ctx: ctx, matrix: m, log: &syncBuffer{}, stop: func() {},
		clock: &testClock{now: time.Now()},
		conf: Config{
			Homeserver: m.URL, Token: token, Room: matrixtest.Room, AdminUser: testAdmin,
			PublicURL: testAudience, StateDir: filepath.Join(t.TempDir(), "state"),
		},
	}
	f.load()
	t.Cleanup(func() { f.stop() })
	return f
}

// load replaces the bridge by one that reads the saved state, as a restart does.
func (f *fixture) load() {
	f.t.Helper()
	f.stop()
	f.stop = func() {}
	log := logrus.New()
	log.SetOutput(f.log)
	bridge, err := newBridge(logrus.NewEntry(log), f.conf, f.clock.Now)
	if err != nil {
		f.t.Fatal(err)
	}
	f.bridge = bridge
}

// run reads the room in the background until the next load.
func (f *fixture) run() {
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	bridge := f.bridge
	go func() {
		defer close(done)
		_ = bridge.Run(ctx)
	}()
	f.stop = func() {
		cancel()
		<-done
	}
}

// do sends r to the bridge.
func (f *fixture) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.bridge.Handler().ServeHTTP(w, r)
	return w
}

// signed returns a request signed by key at the clock's time.
func (f *fixture) signed(key crypto.PrivKey, method, target, body string) *http.Request {
	f.t.Helper()
	r := httptest.NewRequest(method, duetmail.BasePath+target, strings.NewReader(body))
	if err := duetmail.SignRequest(r, []byte(body), testAudience, key, f.clock.Now()); err != nil {
		f.t.Fatal(err)
	}
	return r
}

// call sends a signed request and returns the status with the parsed answer.
func (f *fixture) call(key crypto.PrivKey, method, target, body string) (int, *fastjson.Value) {
	f.t.Helper()
	w := f.do(f.signed(key, method, target, body))
	return w.Code, parse(f.t, w)
}

// want sends a signed request that must be answered with status and code.
func (f *fixture) want(key crypto.PrivKey, method, target, body string, status int, code string) *fastjson.Value {
	f.t.Helper()
	got, v := f.call(key, method, target, body)
	if got != status || duetmail.String(v, "error") != code {
		f.t.Fatalf("%s %s = %d %s, want %d %q", method, target, got, v, status, code)
	}
	return v
}

// pair pairs a new key without the admin page.
func (f *fixture) pair() crypto.PrivKey {
	f.t.Helper()
	key, id := newKey(f.t)
	if err := f.bridge.keys.add(id); err != nil {
		f.t.Fatal(err)
	}
	return key
}

// form sends a form from the bridge's own page.
func (f *fixture) form(path string, cookie *http.Cookie, values url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, duetmail.BasePath+path, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return f.do(r)
}

// signIn signs the admin in and returns the session cookie and the form token.
func (f *fixture) signIn() (*http.Cookie, string) {
	f.t.Helper()
	w := f.form("/sign-in", nil, url.Values{"user": {"admin"}, "password": {testPassword}})
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) != 1 {
		f.t.Fatalf("sign-in = %d %s", w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	match := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(f.page(cookie))
	if match == nil {
		f.t.Fatal("the admin page has no form token")
	}
	return cookie, match[1]
}

// page returns the page as the owner of cookie sees it.
func (f *fixture) page(cookie *http.Cookie) string {
	r := httptest.NewRequest(http.MethodGet, duetmail.BasePath+"/", nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return f.do(r).Body.String()
}

// newKey makes a client key.
func newKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, id
}

// parse parses an answer.
func parse(t *testing.T, w *httptest.ResponseRecorder) *fastjson.Value {
	t.Helper()
	var parser fastjson.Parser
	v, err := parser.ParseBytes(w.Body.Bytes())
	if err != nil {
		t.Fatalf("answer %d is not JSON: %s", w.Code, w.Body)
	}
	return v
}

// bodies returns the message texts of a batch.
func bodies(v *fastjson.Value) string {
	var out []string
	for _, m := range v.GetArray("messages") {
		out = append(out, duetmail.String(m, "body"))
	}
	return strings.Join(out, " ")
}

// eventually waits for a condition that a background goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestPairing follows a key from its request to its approval and expiry.
func TestPairing(t *testing.T) {
	// An unknown key has no access and no request.
	f := newFixture(t)
	key, id := newKey(t)
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusUnauthorized, duetmail.CodeNotPaired)
	f.want(key, http.MethodGet, duetmail.PairPath, "", http.StatusNotFound, duetmail.CodeNoRequest)

	// The page shows the code and the fingerprint only after a sign-in.
	code := duetmail.String(f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, ""), "code")
	if strings.Contains(f.page(nil), code) {
		t.Fatal("the page shows a pairing code to a visitor")
	}
	cookie, csrf := f.signIn()
	print, err := duetmail.Fingerprint(id)
	if err != nil {
		t.Fatal(err)
	}
	if page := f.page(cookie); !strings.Contains(page, code) || !strings.Contains(page, print) {
		t.Fatalf("the page lacks code %s or fingerprint %s:\n%s", code, print, page)
	}

	// An approval wakes the waiting client and gives access.
	answer := make(chan *httptest.ResponseRecorder, 1)
	waiting := f.signed(key, http.MethodGet, duetmail.PairPath+"?wait=50", "")
	go func() { answer <- f.do(waiting) }()
	eventually(t, "the client to wait", func() bool { return len(f.bridge.pairWaits) == 1 })
	if w := f.form("/approve", cookie, url.Values{"csrf": {csrf}, "code": {code}}); w.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %s", w.Code, w.Body)
	}
	if v := parse(t, <-answer); duetmail.String(v, "status") != duetmail.PairApproved {
		t.Fatalf("status = %s", v)
	}
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, "")

	// A code works once.
	if w := f.form("/approve", cookie, url.Values{"csrf": {csrf}, "code": {code}}); w.Code != http.StatusConflict {
		t.Fatalf("second approve = %d", w.Code)
	}

	// The key lasts through a restart, but not beyond 30 days.
	f.load()
	f.clock.Add(keyLifetime - time.Second)
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, "")
	f.clock.Add(time.Second)
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusUnauthorized, duetmail.CodeNotPaired)
}

// TestPairingExpiresAndRejects checks the two ways a request ends unapproved.
func TestPairingExpiresAndRejects(t *testing.T) {
	// A request cannot be approved after ten minutes.
	f := newFixture(t)
	cookie, csrf := f.signIn()
	key, _ := newKey(t)
	code := duetmail.String(f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, ""), "code")
	f.clock.Add(pairLifetime)
	f.want(key, http.MethodGet, duetmail.PairPath, "", http.StatusNotFound, duetmail.CodeNoRequest)
	if w := f.form("/approve", cookie, url.Values{"csrf": {csrf}, "code": {code}}); w.Code != http.StatusConflict {
		t.Fatalf("approve after expiry = %d", w.Code)
	}

	// A second request of a key replaces the code of the first.
	first := duetmail.String(f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, ""), "code")
	second := duetmail.String(f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, ""), "code")
	if w := f.form("/approve", cookie, url.Values{"csrf": {csrf}, "code": {first}}); w.Code != http.StatusConflict {
		t.Fatalf("approve of a replaced code = %d", w.Code)
	}

	// The client learns of a rejection and stays without access.
	if w := f.form("/reject", cookie, url.Values{"csrf": {csrf}, "code": {second}}); w.Code != http.StatusSeeOther {
		t.Fatalf("reject = %d", w.Code)
	}
	if v := f.want(key, http.MethodGet, duetmail.PairPath, "", http.StatusOK, ""); duetmail.String(v, "status") != duetmail.PairRejected {
		t.Fatalf("status = %s", v)
	}
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusUnauthorized, duetmail.CodeNotPaired)
}

// TestPairingLimits checks the bounds on pairing requests.
func TestPairingLimits(t *testing.T) {
	// One caller gets ten requests in ten minutes.
	f := newFixture(t)
	key, _ := newKey(t)
	for range 10 {
		f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, "")
	}
	f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusTooManyRequests, duetmail.CodeRateLimited)
	f.clock.Add(10 * time.Minute)
	f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, "")

	// Different keys cannot grow the list without bound.
	for range maxPairRequests - 1 {
		if _, err := f.bridge.pairing.request(func() peer.ID { _, id := newKey(t); return id }()); err != nil {
			t.Fatal(err)
		}
	}
	other, _ := newKey(t)
	f.want(other, http.MethodPost, duetmail.PairPath, "", http.StatusTooManyRequests, duetmail.CodeRateLimited)
}

// TestSignIn checks who can sign in and what a sign-in leaves behind.
func TestSignIn(t *testing.T) {
	// Refuse a wrong password, and another account without asking Matrix.
	f := newFixture(t)
	f.matrix.AddUser(testPeer, "peer password", true)
	w := f.form("/sign-in", nil, url.Values{"user": {testAdmin}, "password": {"wrong secret"}})
	if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 {
		t.Fatalf("wrong password = %d", w.Code)
	}
	logins := f.matrix.Logins()
	w = f.form("/sign-in", nil, url.Values{"user": {testPeer}, "password": {"peer password"}})
	if w.Code != http.StatusUnauthorized || f.matrix.Logins() != logins {
		t.Fatalf("other account = %d, %d logins", w.Code, f.matrix.Logins()-logins)
	}

	// Refuse a session that whoami gives to another account, and log it out.
	f.matrix.SetWhoami(testPeer)
	before := f.matrix.Sessions(testAdmin)
	w = f.form("/sign-in", nil, url.Values{"user": {testAdmin}, "password": {testPassword}})
	if w.Code != http.StatusUnauthorized || f.matrix.Sessions(testAdmin) != before {
		t.Fatalf("whoami mismatch = %d, %d sessions", w.Code, f.matrix.Sessions(testAdmin)-before)
	}
	f.matrix.SetWhoami("")

	// A sign-in opens a guarded cookie and closes its Matrix session.
	cookie, csrf := f.signIn()
	if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/duet" {
		t.Fatalf("cookie = %v", cookie)
	}
	if got := f.matrix.Sessions(testAdmin); got != before {
		t.Fatalf("the sign-in left %d Matrix sessions open", got-before)
	}

	// Signing out ends the session for every copy of the cookie.
	f.form("/sign-out", cookie, url.Values{"csrf": {csrf}})
	if strings.Contains(f.page(cookie), "Signed in as") {
		t.Fatal("the cookie works after signing out")
	}

	// A session ends by itself.
	cookie, _ = f.signIn()
	f.clock.Add(sessionLifetime)
	if strings.Contains(f.page(cookie), "Signed in as") {
		t.Fatal("the cookie works after its lifetime")
	}

	// Neither the log nor the state holds a password or the token.
	saved := f.log.String()
	files, err := filepath.Glob(filepath.Join(f.conf.StateDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		saved += string(data)
	}
	for _, secret := range []string{testPassword, "wrong secret", f.conf.Token} {
		if strings.Contains(saved, secret) {
			t.Fatalf("the log or the state holds %q", secret)
		}
	}
}

// TestSignInLimit checks that a caller cannot guess on, and that callers are
// told apart by the configured header only.
func TestSignInLimit(t *testing.T) {
	// Send guesses with an address in the header.
	f := newFixture(t)
	guess := func(addr string) int {
		r := httptest.NewRequest(http.MethodPost, "/duet/sign-in", strings.NewReader("user=admin&password=guess"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("X-Caller", addr)
		return f.do(r).Code
	}

	// Without the setting, a caller cannot escape the limit with the header.
	for i := range 5 {
		if code := guess(fmt.Sprintf("192.0.2.%d", i)); code != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d", i, code)
		}
	}
	if code := guess("192.0.2.9"); code != http.StatusTooManyRequests {
		t.Fatalf("sixth guess = %d", code)
	}

	// With it, each caller has its own limit under the common one.
	f.conf.ClientIPHeader = "X-Caller"
	f.load()
	allowed := 0
	for i := range 60 {
		if guess(fmt.Sprintf("192.0.2.%d", i/6)) == http.StatusUnauthorized {
			allowed++
		}
	}
	if allowed != 30 {
		t.Fatalf("%d guesses were allowed, want 30", allowed)
	}
}

// TestAdminForms checks that a form needs the session, the page and the token.
func TestAdminForms(t *testing.T) {
	// Open a request that every bad form tries to approve.
	f := newFixture(t)
	key, id := newKey(t)
	code := duetmail.String(f.want(key, http.MethodPost, duetmail.PairPath, "", http.StatusOK, ""), "code")
	cookie, csrf := f.signIn()
	send := func(origin, site, token string, cookie *http.Cookie) int {
		values := url.Values{"csrf": {token}, "code": {code}}
		r := httptest.NewRequest(http.MethodPost, "/duet/approve", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", site)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		return f.do(r).Code
	}

	// Refuse each form that lacks one of them.
	for name, got := range map[string]int{
		"no session":   send(testOrigin, "same-origin", csrf, nil),
		"no origin":    send("", "", csrf, cookie),
		"null origin":  send("null", "same-origin", csrf, cookie),
		"other origin": send("https://evil.example", "cross-site", csrf, cookie),
		"other site":   send(testOrigin, "same-site", csrf, cookie),
		"no token":     send(testOrigin, "same-origin", "", cookie),
		"wrong token":  send(testOrigin, "same-origin", csrf+"x", cookie),
	} {
		if got != http.StatusForbidden && got != http.StatusUnauthorized {
			t.Errorf("%s = %d", name, got)
		}
	}
	if _, ok, _ := f.bridge.keys.get(id); ok {
		t.Fatal("a refused form paired the key")
	}

	// A sign-in from another page is refused before the password is checked.
	logins := f.matrix.Logins()
	r := httptest.NewRequest(http.MethodPost, "/duet/sign-in", strings.NewReader("user=admin&password="+testPassword))
	r.Header.Set("Origin", "https://evil.example")
	if w := f.do(r); w.Code != http.StatusForbidden || f.matrix.Logins() != logins {
		t.Fatalf("sign-in from another page = %d", w.Code)
	}
}

// TestRevoke checks that a revoked key loses access at once, even while it
// waits for a message.
func TestRevoke(t *testing.T) {
	// Let the client wait.
	f := newFixture(t)
	key := f.pair()
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cookie, csrf := f.signIn()
	answer := make(chan *httptest.ResponseRecorder, 1)
	waiting := f.signed(key, http.MethodGet, duetmail.MessagesPath+"?wait=50", "")
	go func() { answer <- f.do(waiting) }()
	eventually(t, "the client to wait", func() bool { return len(f.bridge.messageWaits) == 1 })

	// Revoke its key on the page.
	if !strings.Contains(f.page(cookie), id.String()) {
		t.Fatal("the page does not list the paired key")
	}
	if w := f.form("/revoke", cookie, url.Values{"csrf": {csrf}, "peer": {id.String()}}); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke = %d", w.Code)
	}
	if v := parse(t, <-answer); duetmail.String(v, "error") != duetmail.CodeNotPaired {
		t.Fatalf("waiting client got %s", v)
	}

	// The revocation survives a restart.
	f.load()
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusUnauthorized, duetmail.CodeNotPaired)
}

// TestSignatures checks that a signature covers every part of a request.
func TestSignatures(t *testing.T) {
	// Change one part of a signed request at a time.
	f := newFixture(t)
	key, target, body := f.pair(), duetmail.AckPath+"?a=1", `{"cursor":"x"}`
	for name, change := range map[string]func(r *http.Request){
		"method":      func(r *http.Request) { r.Method = http.MethodGet; r.URL.Path = "/duet/api/messages" },
		"path":        func(r *http.Request) { r.URL.Path = "/duet/api/messages" },
		"query":       func(r *http.Request) { r.URL.RawQuery = "a=2" },
		"query order": func(r *http.Request) { r.URL.RawQuery = "" },
		"body":        func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(`{"cursor":"y"}`)) },
		"time": func(r *http.Request) {
			r.Header.Set("X-Duet-Time", fmt.Sprint(f.clock.Now().Unix()+1))
		},
		"nonce": func(r *http.Request) { r.Header.Set("X-Duet-Nonce", strings.Repeat("ab", 16)) },
	} {
		r := f.signed(key, http.MethodPost, target, body)
		change(r)
		if v := parse(t, f.do(r)); duetmail.String(v, "error") != duetmail.CodeBadSignature {
			t.Errorf("changed %s: %s", name, v)
		}
	}

	// Refuse a signature for another bridge and one by another paired key.
	r := httptest.NewRequest(http.MethodGet, "/duet/api/messages", nil)
	if err := duetmail.SignRequest(r, nil, "https://other.example.org/duet", key, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if v := parse(t, f.do(r)); duetmail.String(v, "error") != duetmail.CodeBadSignature {
		t.Errorf("other bridge: %s", v)
	}
	r = f.signed(key, http.MethodGet, duetmail.MessagesPath, "")
	r.Header.Set("X-Duet-Peer", f.signed(f.pair(), http.MethodGet, duetmail.MessagesPath, "").Header.Get("X-Duet-Peer"))
	if v := parse(t, f.do(r)); duetmail.String(v, "error") != duetmail.CodeBadSignature {
		t.Errorf("other key: %s", v)
	}

	// Accept a signing time within a minute only.
	for offset, code := range map[time.Duration]string{
		-61 * time.Second: duetmail.CodeBadTime, -59 * time.Second: "", 59 * time.Second: "", 62 * time.Second: duetmail.CodeBadTime,
	} {
		r := httptest.NewRequest(http.MethodGet, "/duet/api/messages", nil)
		if err := duetmail.SignRequest(r, nil, testAudience, key, f.clock.Now().Add(offset)); err != nil {
			t.Fatal(err)
		}
		if v := parse(t, f.do(r)); duetmail.String(v, "error") != code {
			t.Errorf("offset %s: %s", offset, v)
		}
	}
	if w := f.do(httptest.NewRequest(http.MethodGet, "/duet/api/messages", nil)); w.Code != http.StatusUnauthorized {
		t.Errorf("unsigned = %d", w.Code)
	}
}

// TestReplay checks that a request works once, also across a restart.
func TestReplay(t *testing.T) {
	// Send the same request twice.
	f := newFixture(t)
	key := f.pair()
	first := f.signed(key, http.MethodGet, duetmail.MessagesPath, "")
	if w := f.do(first.Clone(f.ctx)); w.Code != http.StatusOK {
		t.Fatalf("first = %d", w.Code)
	}
	if v := parse(t, f.do(first.Clone(f.ctx))); duetmail.String(v, "error") != duetmail.CodeReplayed {
		t.Fatalf("repeat = %s", v)
	}

	// A restart does not forget it, and later its time alone rules it out.
	f.load()
	if v := parse(t, f.do(first.Clone(f.ctx))); duetmail.String(v, "error") != duetmail.CodeReplayed {
		t.Fatalf("repeat after a restart = %s", v)
	}
	f.clock.Add(duetmail.MaxClockSkew + time.Second)
	if v := parse(t, f.do(first.Clone(f.ctx))); duetmail.String(v, "error") != duetmail.CodeBadTime {
		t.Fatalf("late repeat = %s", v)
	}

	// A full window refuses requests until the old ones have expired.
	expires := f.clock.Now().Add(duetmail.MaxClockSkew)
	for i := range maxReplayEntries {
		f.bridge.replay.used = append(f.bridge.replay.used, usedNonce{id: fmt.Sprint(i), expiresAt: expires})
	}
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusTooManyRequests, duetmail.CodeRateLimited)
	f.clock.Add(duetmail.MaxClockSkew + time.Second)
	f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, "")
	if got := len(f.bridge.replay.used); got != 1 {
		t.Fatalf("the window kept %d expired requests", got-1)
	}
}

// TestReceive checks that no message is lost or repeated over outages,
// restarts and capped syncs, and that a read position is kept.
func TestReceive(t *testing.T) {
	// Read the first messages, without the client's own.
	f := newFixture(t)
	f.matrix.PageLimit = 3
	key := f.pair()
	f.matrix.Post(testPeer, "m1")
	f.matrix.Post(testBot, "mine")
	f.run()
	v := f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=5", "", http.StatusOK, "")
	if bodies(v) != "m1" || !v.GetBool("matrix_connected") {
		t.Fatalf("first batch = %s", v)
	}

	// Without an acknowledgment the same messages come again.
	if v := f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, ""); bodies(v) != "m1" {
		t.Fatalf("batch without ack = %s", v)
	}
	cursor := duetmail.String(v, "cursor")
	f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+cursor+`"}`, http.StatusOK, "")

	// Miss more messages than one sync returns while the bridge is stopped.
	f.load()
	for i := 2; i <= 12; i++ {
		f.matrix.Post(testPeer, fmt.Sprintf("m%d", i))
	}
	f.run()
	v = f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=5", "", http.StatusOK, "")
	if want := "m2 m3 m4 m5 m6 m7 m8 m9 m10 m11 m12"; bodies(v) != want {
		t.Fatalf("backfill = %q, want %q", bodies(v), want)
	}

	// An unacknowledged batch and the position survive a restart.
	f.load()
	if v := f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, ""); !strings.HasPrefix(bodies(v), "m2 ") {
		t.Fatalf("batch after a restart = %s", v)
	}
	last := duetmail.String(v, "cursor")
	middle := duetmail.String(v.GetArray("messages")[4], "cursor")
	f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+middle+`"}`, http.StatusOK, "")
	f.load()
	if v := f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, ""); bodies(v) != "m7 m8 m9 m10 m11 m12" {
		t.Fatalf("batch after an ack and a restart = %s", v)
	}

	// A late repeat of an older ack does not move the position back.
	f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+last+`"}`, http.StatusOK, "")
	v = f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+middle+`"}`, http.StatusOK, "")
	if duetmail.String(v, "cursor") != last {
		t.Fatalf("old ack = %s, want %s", v, last)
	}
	if v := f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, ""); bodies(v) != "" {
		t.Fatalf("batch after the last ack = %s", v)
	}

	// Refuse cursors that were never given out.
	for _, bad := range []string{"", "5", "zz", last + "9", "00000000-1"} {
		f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+bad+`"}`, http.StatusBadRequest, duetmail.CodeBadRequest)
	}
	f.want(key, http.MethodGet, duetmail.MessagesPath+"?after="+last+"9", "", http.StatusBadRequest, duetmail.CodeBadRequest)
}

// TestLongPoll checks that a waiting request ends at a message and at its
// timeout, and that the bridge reports an outage.
func TestLongPoll(t *testing.T) {
	// Wait for the bridge to follow the room.
	f := newFixture(t)
	key := f.pair()
	f.run()
	eventually(t, "the first sync", f.bridge.connected.Load)

	// A message ends the wait.
	answer := make(chan *httptest.ResponseRecorder, 1)
	waiting := f.signed(key, http.MethodGet, duetmail.MessagesPath+"?wait=50", "")
	go func() { answer <- f.do(waiting) }()
	eventually(t, "the client to wait", func() bool { return len(f.bridge.messageWaits) == 1 })
	f.matrix.Post(testPeer, "wake up")
	select {
	case w := <-answer:
		if v := parse(t, w); bodies(v) != "wake up" {
			t.Fatalf("batch = %s", v)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the message did not end the wait")
	}

	// Without one, the wait ends on time with an empty batch.
	cursor := duetmail.String(f.want(key, http.MethodGet, duetmail.MessagesPath, "", http.StatusOK, ""), "cursor")
	start := time.Now()
	v := f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=1&after="+cursor, "", http.StatusOK, "")
	if took := time.Since(start); bodies(v) != "" || duetmail.String(v, "cursor") != cursor || took < time.Second || took > 5*time.Second {
		t.Fatalf("batch after %s = %s", took, v)
	}
	f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=x", "", http.StatusBadRequest, duetmail.CodeBadRequest)

	// An outage shows in the answer, and the bridge recovers from it.
	f.matrix.SetDown(true)
	eventually(t, "the outage", func() bool { return !f.bridge.connected.Load() })
	f.matrix.SetDown(false)
	f.matrix.Post(testPeer, "back")
	if v := f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=20&after="+cursor, "", http.StatusOK, ""); bodies(v) != "back" {
		t.Fatalf("batch after the outage = %s", v)
	}
}

// TestWaitIsCapped checks the longest wait and the number of waiting requests.
func TestWaitIsCapped(t *testing.T) {
	// Ask for more than the longest wait.
	slots := make(chan struct{}, 1)
	ctx, release, err := startWait(httptest.NewRequest(http.MethodGet, "/?wait=600", nil), slots)
	if err != nil {
		t.Fatal(err)
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > duetmail.MaxWait {
		t.Fatalf("the wait ends in %s", time.Until(deadline))
	}

	// A second request finds no place until the first is done.
	if _, _, err := startWait(httptest.NewRequest(http.MethodGet, "/", nil), slots); err == nil {
		t.Fatal("a second request got a place")
	}
	release()
	if len(slots) != 0 {
		t.Fatal("the place was not given back")
	}
}

// TestSend checks that a repeated send reaches the room once.
func TestSend(t *testing.T) {
	// Repeat a send.
	f := newFixture(t)
	key := f.pair()
	send := `{"client_msg_id":"one","text":"hello"}`
	first := f.want(key, http.MethodPost, duetmail.MessagesPath, send, http.StatusOK, "")
	again := f.want(key, http.MethodPost, duetmail.MessagesPath, send, http.StatusOK, "")
	if duetmail.String(first, "event_id") != duetmail.String(again, "event_id") || !again.GetBool("repeat") || first.GetBool("repeat") {
		t.Fatalf("first %s, repeat %s", first, again)
	}

	// Repeat one whose answer was lost on the way from Matrix, also after a
	// restart.
	f.matrix.DropSends(2)
	lost := `{"client_msg_id":"two","text":"lost answer"}`
	f.want(key, http.MethodPost, duetmail.MessagesPath, lost, http.StatusServiceUnavailable, duetmail.CodeUnavailable)
	f.want(key, http.MethodPost, duetmail.MessagesPath, lost, http.StatusServiceUnavailable, duetmail.CodeUnavailable)
	f.load()
	f.want(key, http.MethodPost, duetmail.MessagesPath, lost, http.StatusOK, "")
	f.want(key, http.MethodPost, duetmail.MessagesPath, send, http.StatusOK, "")

	// Repeat one at the same time.
	var group sync.WaitGroup
	for range 8 {
		r := f.signed(key, http.MethodPost, duetmail.MessagesPath, `{"client_msg_id":"three","text":"all at once"}`)
		group.Go(func() {
			if w := f.do(r); w.Code != http.StatusOK {
				t.Errorf("concurrent send = %d %s", w.Code, w.Body)
			}
		})
	}
	group.Wait()
	if got := strings.Join(f.matrix.Bodies(testBot), ", "); got != "hello, lost answer, all at once" {
		t.Fatalf("the room got %q", got)
	}

	// Refuse the same ID for another text, and texts that cannot be sent.
	f.want(key, http.MethodPost, duetmail.MessagesPath, `{"client_msg_id":"one","text":"other"}`, http.StatusConflict, duetmail.CodeConflict)
	f.want(key, http.MethodPost, duetmail.MessagesPath, `{"client_msg_id":"four"}`, http.StatusBadRequest, duetmail.CodeBadRequest)
	f.want(key, http.MethodPost, duetmail.MessagesPath, `{"text":"no id"}`, http.StatusBadRequest, duetmail.CodeBadRequest)
	f.want(key, http.MethodPost, duetmail.MessagesPath, `not json`, http.StatusBadRequest, duetmail.CodeBadRequest)
	long := `{"client_msg_id":"five","text":"` + strings.Repeat("a", duetmail.MaxTextBytes+1) + `"}`
	f.want(key, http.MethodPost, duetmail.MessagesPath, long, http.StatusRequestEntityTooLarge, duetmail.CodeTooLarge)
}

// TestMailboxPauses checks that a full mailbox stops reading and loses nothing.
func TestMailboxPauses(t *testing.T) {
	// Fill the mailbox by size, then post more than it has space for.
	f := newFixture(t)
	key := f.pair()
	f.run()
	eventually(t, "the first sync", f.bridge.connected.Load)
	text := strings.Repeat("x", 50000)
	const fill, more = maxUnreadBytes/50000 + 1, 120
	const count = fill + more
	for range fill {
		f.matrix.Post(testPeer, text)
	}
	eventually(t, "a full mailbox", func() bool { _, space, _ := f.bridge.mailbox.position(); return !space })
	for range more {
		f.matrix.Post(testPeer, text)
	}

	// Read and acknowledge batch by batch until every message has come.
	got := 0
	for got < count {
		v := f.want(key, http.MethodGet, duetmail.MessagesPath+"?wait=5", "", http.StatusOK, "")
		n := len(v.GetArray("messages"))
		if n == 0 {
			t.Fatalf("got %d messages, want %d", got, count)
		}
		got += n
		f.want(key, http.MethodPost, duetmail.AckPath, `{"cursor":"`+duetmail.String(v, "cursor")+`"}`, http.StatusOK, "")
	}
	if got != count {
		t.Fatalf("got %d messages, want %d", got, count)
	}
}

// TestDoorbell checks that the doorbell rings once for messages left unread and
// learns nothing but their number.
func TestDoorbell(t *testing.T) {
	// Use a command that records its environment and arguments.
	f := newFixture(t)
	out := filepath.Join(t.TempDir(), "rings")
	script := filepath.Join(t.TempDir(), "ring")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$DUET_BRIDGE_UNREAD $#\" >>'"+out+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.conf.DoorbellCommand, f.conf.DoorbellDelay = script, 20*time.Millisecond
	f.load()

	// Leave two messages unread.
	f.matrix.Post(testPeer, "one")
	f.matrix.Post(testPeer, "two")
	f.run()
	rings := func() string { data, _ := os.ReadFile(out); return string(data) }
	eventually(t, "the doorbell", func() bool { return rings() != "" })
	time.Sleep(100 * time.Millisecond)
	if got := rings(); got != "2 0\n" {
		t.Fatalf("rings = %q, want one for 2 messages", got)
	}
}

// TestJoin checks that the bridge enters its room only when asked to.
func TestJoin(t *testing.T) {
	// Use an account that has only been invited.
	f := newFixture(t)
	f.conf.Token = f.matrix.AddUser("@invited:example.org", "p", false)
	f.load()
	f.run()
	eventually(t, "the refusal", func() bool { return strings.Contains(f.log.String(), "has not joined the room") })

	// Accept the invite.
	f.conf.Join = true
	f.load()
	f.run()
	eventually(t, "the first sync", f.bridge.connected.Load)
}

// TestPage checks the paths, the headers and the parts of the page that a
// browser relies on.
func TestPage(t *testing.T) {
	// Unknown paths are not found, whatever their method.
	f := newFixture(t)
	for _, path := range []string{"/duet/x", "/duet/api", "/duet/api/x", "/duet/page.css", "/duetx", "/"} {
		if w := f.do(httptest.NewRequest(http.MethodGet, path, nil)); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d", path, w.Code)
		}
	}
	if w := f.do(httptest.NewRequest(http.MethodGet, "/duet", nil)); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/duet/" {
		t.Errorf("GET /duet = %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := f.do(httptest.NewRequest(http.MethodGet, "/duet/approve", nil)); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /duet/approve = %d", w.Code)
	}

	// The policy allows the style sheet exactly as the page carries it, and no
	// script, frame or other origin.
	w := f.do(httptest.NewRequest(http.MethodGet, "/duet/", nil))
	page, policy := w.Body.String(), w.Header().Get("Content-Security-Policy")
	style := regexp.MustCompile(`(?s)<style>(.*)</style>`).FindStringSubmatch(page)
	if style == nil || style[1] != pageStyle || !strings.Contains(policy, styleHash()) {
		t.Fatalf("the page's style does not match its policy %q", policy)
	}
	for _, part := range []string{"default-src 'none'", "frame-ancestors 'none'", "form-action 'self'", "base-uri 'none'"} {
		if !strings.Contains(policy, part) {
			t.Errorf("the policy lacks %s", part)
		}
	}
	if strings.Contains(page, "<script") || strings.Contains(page, testAdmin) {
		t.Error("the sign-in page holds a script or names the admin")
	}
	if got := w.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("Cache-Control = %q", got)
	}

	// Every label names a field, and the password field is one for a manager.
	for _, part := range []string{`<label for="user">`, `id="user"`, `<label for="password">`, `id="password"`, `type="password"`, `autocomplete="current-password"`, `action="/duet/sign-in"`} {
		if !strings.Contains(page, part) {
			t.Errorf("the sign-in form lacks %s", part)
		}
	}
}

// TestConfig checks that a mistake in the configuration stops the start.
func TestConfig(t *testing.T) {
	// Change one setting at a time.
	f := newFixture(t)
	for name, change := range map[string]func(c *Config){
		"plain homeserver": func(c *Config) { c.Homeserver = "http://matrix.example.org" },
		"plain public URL": func(c *Config) { c.PublicURL = "http://bridge.example.org/duet" },
		"other path":       func(c *Config) { c.PublicURL = "https://bridge.example.org/mail" },
		"room alias":       func(c *Config) { c.Room = "#room:example.org" },
		"short admin name": func(c *Config) { c.AdminUser = "admin" },
		"relative command": func(c *Config) { c.DoorbellCommand = "ring" },
		"no state":         func(c *Config) { c.StateDir = "" },
	} {
		conf := f.conf
		change(&conf)
		if _, err := New(logrus.NewEntry(logrus.New()), conf); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	// Refuse the mailbox of another room, a loose mode and a damaged file.
	if err := f.bridge.mailbox.receive(nil, "s1"); err != nil {
		t.Fatal(err)
	}
	conf := f.conf
	conf.Room = "!other:example.org"
	if _, err := New(logrus.NewEntry(logrus.New()), conf); err == nil {
		t.Error("another room's mailbox was accepted")
	}
	path := filepath.Join(f.conf.StateDir, "mailbox.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mailbox mode = %v, %v", info.Mode(), err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(logrus.NewEntry(logrus.New()), f.conf); err == nil {
		t.Error("a damaged mailbox was accepted")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(logrus.NewEntry(logrus.New()), f.conf); err == nil {
		t.Error("a mailbox others can read was accepted")
	}

	// Never act as the admin's own account.
	f = newFixture(t)
	f.matrix.SetWhoami(testAdmin)
	f.run()
	eventually(t, "the refusal", func() bool { return strings.Contains(f.log.String(), "belongs to the admin's account") })
}
