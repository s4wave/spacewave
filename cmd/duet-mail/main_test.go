package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/s4wave/spacewave/cmd/internal/duetbridge"
	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom/matrixtest"
	"github.com/sirupsen/logrus"
)

const (
	testAdmin    = "@admin:example.org"
	testBot      = "@bot:example.org"
	testPeer     = "@peer:example.org"
	testPassword = "correct horse battery"
)

// admin is the admin's browser.
type admin struct {
	// t receives the failures.
	t *testing.T
	// base is where the browser reaches the bridge.
	base string
	// origin is what the browser sends as the page's origin.
	origin string
	// cookie and csrf belong to the session.
	cookie *http.Cookie
	csrf   string
}

// signIn opens the admin's session.
func (a *admin) signIn() {
	a.t.Helper()
	resp := a.post("/sign-in", url.Values{"user": {testAdmin}, "password": {testPassword}})
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) != 1 {
		a.t.Fatalf("sign-in = %d", resp.StatusCode)
	}
	a.cookie = resp.Cookies()[0]
	a.csrf = regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(a.page())[1]
}

// post sends a form of the page and does not follow the redirect.
func (a *admin) post(path string, values url.Values) *http.Response {
	a.t.Helper()
	values.Set("csrf", a.csrf)
	req, err := http.NewRequest(http.MethodPost, a.base+path, strings.NewReader(values.Encode()))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", a.origin)
	return a.do(req)
}

// do sends a request with the session's cookie.
func (a *admin) do(req *http.Request) *http.Response {
	a.t.Helper()
	if a.cookie != nil {
		req.AddCookie(a.cookie)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		a.t.Fatal(err)
	}
	return resp
}

// page returns the page.
func (a *admin) page() string {
	a.t.Helper()
	req, err := http.NewRequest(http.MethodGet, a.base+"/", nil)
	if err != nil {
		a.t.Fatal(err)
	}
	resp := a.do(req)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return string(data)
}

// decide approves or rejects the request a client printed, after checking that
// the page shows the same code and fingerprint.
func (a *admin) decide(path string, request *fastjson.Value) {
	a.t.Helper()
	code, print := duetmail.String(request, "code"), duetmail.String(request, "fingerprint")
	if page := a.page(); code == "" || print == "" || !strings.Contains(page, code) || !strings.Contains(page, print) {
		a.t.Fatalf("the page does not show the request %s", request)
	}
	if resp := a.post(path, url.Values{"code": {code}}); resp.StatusCode != http.StatusSeeOther {
		a.t.Fatalf("%s = %d", path, resp.StatusCode)
	}
}

// revokeAll revokes every key on the page.
func (a *admin) revokeAll() {
	a.t.Helper()
	for _, match := range regexp.MustCompile(`name="peer" value="([^"]+)"`).FindAllStringSubmatch(a.page(), -1) {
		if resp := a.post("/revoke", url.Values{"peer": {match[1]}}); resp.StatusCode != http.StatusSeeOther {
			a.t.Fatalf("revoke = %d", resp.StatusCode)
		}
	}
}

// fixture is a running bridge with a client key path.
type fixture struct {
	t      *testing.T
	matrix *matrixtest.Server
	admin  *admin
	server string
	key    string
	// front, when set, answers requests before the bridge sees them. It
	// returns false to pass a request on.
	front atomic.Pointer[func(w http.ResponseWriter, r *http.Request) bool]
}

// newFixture starts a homeserver and a bridge.
func newFixture(t *testing.T) *fixture {
	// Start the homeserver.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := &fixture{t: t, matrix: matrixtest.NewServer(ctx), key: filepath.Join(t.TempDir(), "keys", "key.pem")}
	token := f.matrix.AddUser(testBot, "bot password", true)
	f.matrix.AddUser(testAdmin, testPassword, true)

	// Open the bridge's address before its configuration names it.
	var handler http.Handler
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if front := f.front.Load(); front != nil && (*front)(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	}))
	origin := "http://" + srv.Listener.Addr().String()
	f.server = origin + duetmail.BasePath
	log := logrus.New()
	log.SetOutput(io.Discard)
	bridge, err := duetbridge.New(logrus.NewEntry(log), duetbridge.Config{
		Homeserver: f.matrix.URL, Token: token, Room: matrixtest.Room, AdminUser: testAdmin, PublicURL: f.server, StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run it.
	handler = bridge.Handler()
	srv.Start()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = bridge.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		srv.CloseClientConnections()
		srv.Close()
		<-done
	})
	f.admin = &admin{t: t, base: f.server, origin: origin}
	f.admin.signIn()
	return f
}

// result is the outcome of a command.
type result struct {
	code           int
	stdout, stderr string
}

// run runs a command to its end.
func (f *fixture) run(stdin, name string, args ...string) result {
	var stdout, stderr bytes.Buffer
	args = append([]string{name, "--server", f.server, "--key", f.key}, args...)
	code := run(context.Background(), args, strings.NewReader(stdin), &stdout, &stderr)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// pair runs the pair command and lets the admin answer it with path.
func (f *fixture) pair(path string) result {
	// Read the request while the command waits.
	f.t.Helper()
	r, w := io.Pipe()
	var stderr bytes.Buffer
	code := make(chan int, 1)
	go func() {
		code <- run(context.Background(), []string{"pair", "--server", f.server, "--key", f.key, "--timeout", "20s"}, nil, w, &stderr)
		_ = w.Close()
	}()
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	if err != nil {
		f.t.Fatalf("pair printed no request: %v %s", err, stderr.String())
	}
	f.admin.decide(path, parse(f.t, string(buf[:n])))

	// Collect the rest.
	rest, err := io.ReadAll(r)
	if err != nil {
		f.t.Fatal(err)
	}
	return result{code: <-code, stdout: string(rest), stderr: stderr.String()}
}

// parse parses one line of output.
func parse(t *testing.T, line string) *fastjson.Value {
	t.Helper()
	v, err := fastjson.Parse(line)
	if err != nil || strings.Count(line, "\n") != 1 {
		t.Fatalf("want one line of JSON, got %q", line)
	}
	return v
}

// TestCommands runs each command against a real bridge.
func TestCommands(t *testing.T) {
	// Pair, leaving a private key file and no key on the output.
	f := newFixture(t)
	if got := f.run("", "wait"); got.code != exitError || !strings.Contains(got.stderr, "run duet-mail pair first") {
		t.Fatalf("wait without a key = %+v", got)
	}
	got := f.pair("/approve")
	if got.code != exitOK || duetmail.String(parse(t, got.stdout), "status") != duetmail.PairApproved {
		t.Fatalf("pair = %+v", got)
	}
	info, err := os.Stat(f.key)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %v, %v", info, err)
	}

	// Exit from wait at a message.
	outcome := make(chan result, 1)
	go func() { outcome <- f.run("", "wait") }()
	select {
	case got := <-outcome:
		t.Fatalf("wait ended without a message: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}
	f.matrix.Post(testPeer, "hello\nDuet")
	got = <-outcome
	v := parse(t, got.stdout)
	if got.code != exitOK || duetmail.String(v, "messages", "0", "body") != "hello\nDuet" || duetmail.String(v, "messages", "0", "sender") != testPeer {
		t.Fatalf("wait = %+v", got)
	}

	// Get the message again until it is acknowledged, then time out.
	if again := f.run("", "wait"); again.stdout != got.stdout {
		t.Fatalf("second wait = %+v, want %+v", again, got)
	}
	if got := f.run("", "ack", duetmail.String(v, "cursor")); got.code != exitOK {
		t.Fatalf("ack = %+v", got)
	}
	start := time.Now()
	if got := f.run("", "wait", "--timeout", "1s"); got.code != exitTimeout || got.stdout != "" {
		t.Fatalf("wait after ack = %+v", got)
	}
	if took := time.Since(start); took < time.Second || took > 5*time.Second {
		t.Fatalf("the timeout took %s", took)
	}

	// Send from a flag and from stdin, once for one ID.
	for range 2 {
		if got := f.run("", "send", "--text", "from a flag", "--id", "one"); got.code != exitOK {
			t.Fatalf("send = %+v", got)
		}
	}
	if got := f.run("from stdin\n", "send"); got.code != exitOK || duetmail.String(parse(t, got.stdout), "event_id") == "" {
		t.Fatalf("send = %+v", got)
	}
	if got := strings.Join(f.matrix.Bodies(testBot), ", "); got != "from a flag, from stdin" {
		t.Fatalf("the room got %q", got)
	}

	// End a waiting client when its key is revoked.
	go func() { outcome <- f.run("", "wait") }()
	time.Sleep(200 * time.Millisecond)
	f.admin.revokeAll()
	if got := <-outcome; got.code != exitNotPaired {
		t.Fatalf("wait with a revoked key = %+v", got)
	}
	if got := f.run("", "send", "--text", "x"); got.code != exitNotPaired {
		t.Fatalf("send with a revoked key = %+v", got)
	}

	// Report a rejection.
	if got := f.pair("/reject"); got.code != exitNotApproved {
		t.Fatalf("rejected pair = %+v", got)
	}
}

// TestRetry checks that failures on the way do not end or repeat a command.
func TestRetry(t *testing.T) {
	// Pair, then fail the next requests in the ways a proxy does.
	f := newFixture(t)
	if got := f.pair("/approve"); got.code != exitOK {
		t.Fatalf("pair = %+v", got)
	}
	var count atomic.Int32
	front := func(w http.ResponseWriter, r *http.Request) bool {
		switch count.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
		case 2:
			panic(http.ErrAbortHandler)
		default:
			return false
		}
		return true
	}
	f.front.Store(&front)

	// The wait goes on until the message. Go's transport may repeat a request on
	// a broken connection by itself, with the nonce it had.
	f.matrix.Post(testPeer, "after the outage")
	got := f.run("", "wait", "--timeout", "20s")
	if got.code != exitOK || !strings.Contains(got.stdout, "after the outage") || count.Load() < 3 || !strings.Contains(got.stderr, "trying again") {
		t.Fatalf("wait = %+v", got)
	}

	// A send whose answer is lost after the bridge handled it goes out once.
	count.Store(0)
	lose := func(w http.ResponseWriter, r *http.Request) bool {
		if count.Add(1) != 1 {
			return false
		}
		req := r.Clone(r.Context())
		req.RequestURI = ""
		target, err := url.Parse(f.server)
		if err != nil {
			t.Error(err)
			return true
		}
		req.URL.Scheme, req.URL.Host = target.Scheme, target.Host
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Errorf("passing the send on = %v, %v", resp, err)
		}
		panic(http.ErrAbortHandler)
	}
	f.front.Store(&lose)
	if got := f.run("", "send", "--text", "only once"); got.code != exitOK || !parse(t, got.stdout).GetBool("repeat") {
		t.Fatalf("send = %+v", got)
	}
	if got := f.matrix.Bodies(testBot); len(got) != 1 {
		t.Fatalf("the room got %q", got)
	}

	// Without an answer, a command ends at its timeout.
	down := func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	f.front.Store(&down)
	if got := f.run("", "wait", "--timeout", "1500ms"); got.code != exitTimeout {
		t.Fatalf("wait during an outage = %+v", got)
	}

	// An answer that no repeat can change ends it at once.
	missing := func(w http.ResponseWriter, r *http.Request) bool {
		http.NotFound(w, r)
		return true
	}
	f.front.Store(&missing)
	if got := f.run("", "wait", "--timeout", "10s"); got.code != exitError || strings.Contains(got.stderr, "trying again") {
		t.Fatalf("wait at a wrong address = %+v", got)
	}
}

// TestArguments checks the refusals that need no bridge.
func TestArguments(t *testing.T) {
	// Refuse wrong arguments.
	key := filepath.Join(t.TempDir(), "key.pem")
	if _, err := createKey(key, false); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{},
		{"listen"},
		{"wait", "--nope"},
		{"wait", "--key", key, "extra"},
		{"ack", "--key", key},
		{"wait", "--key", key, "--timeout", "-1s"},
		{"wait", "--key", key, "--server", "http://bridge.example.org/duet"},
		{"send", "--key", key},
	} {
		if code := run(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%q = %d, want %d", args, code, exitUsage)
		}
	}
	for _, args := range [][]string{{"help"}, {"wait", "-h"}} {
		if code := run(context.Background(), args, nil, io.Discard, io.Discard); code != exitOK {
			t.Errorf("%q = %d, want %d", args, code, exitOK)
		}
	}

	// Refuse a key file that others can read, without printing the key.
	if err := os.Chmod(key, 0o640); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"wait", "--key", key}, nil, io.Discard, &stderr); code != exitError || !strings.Contains(stderr.String(), "0600") {
		t.Errorf("loose key = %d %s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "PRIVATE") {
		t.Error("the key was printed")
	}

	// Accept it when told that the folder keeps no modes.
	if _, err := loadKey(key, false, true); err != nil {
		t.Errorf("shared key: %v", err)
	}
}
