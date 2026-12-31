//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/s4wave/spacewave/cmd/internal/duetmail"
	"github.com/s4wave/spacewave/cmd/internal/matrixroom/matrixtest"
)

// e2eHost is the bridge's public name, which only the test's proxy resolves.
const e2eHost = "bridge.example.org"

// testProxy is an HTTPS proxy that ends TLS with its own CA, as the one in a
// cloud session does, and passes the requests to the bridge.
type testProxy struct {
	// url is the proxy's address.
	url string
	// caFile holds the CA a client must trust.
	caFile string
	// target is the bridge's loopback address, which changes at a restart.
	target atomic.Pointer[url.URL]
}

// newTestProxy starts a proxy.
func newTestProxy(t *testing.T) *testProxy {
	// Make a certificate for the public name that is its own CA.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test proxy"}, DNSNames: []string{e2eHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	p := &testProxy{caFile: filepath.Join(t.TempDir(), "ca.pem")}
	if err := os.WriteFile(p.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pass requests on with the public name as their host, as Caddy does.
	inner := &httputil.ReverseProxy{ErrorLog: nil, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(p.target.Load())
		r.Out.Host = r.In.Host
	}, ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
		w.WriteHeader(http.StatusBadGateway)
	}}
	tunnels := &tunnelListener{conns: make(chan net.Conn), done: make(chan struct{})}
	server := &http.Server{Handler: inner, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(tunnels) }()

	// Accept only tunnels to the public name.
	conf := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != e2eHost+":443" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		select {
		case tunnels.conns <- tls.Server(conn, conf):
		case <-tunnels.done:
			_ = conn.Close()
		}
	}))
	p.url = front.URL
	t.Cleanup(func() {
		_ = server.Close()
		front.Close()
	})
	return p
}

// tunnelListener is a listener for the tunnels the proxy opens.
type tunnelListener struct {
	// conns passes each tunnel to Accept.
	conns chan net.Conn
	// done is closed by Close.
	done chan struct{}
	// once closes done.
	once sync.Once
}

// Accept returns the next tunnel.
func (l *tunnelListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close ends Accept.
func (l *tunnelListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

// Addr returns a placeholder.
func (l *tunnelListener) Addr() net.Addr { return &net.TCPAddr{} }

// TestEndToEnd runs the two built programs against the stand-in homeserver,
// with the client behind a proxy that ends TLS.
func TestEndToEnd(t *testing.T) {
	// Build both programs.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bin := t.TempDir()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".", "../duet-bridge").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	// Prepare the homeserver, the token file and the proxy.
	m := matrixtest.NewServer(ctx)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(m.AddUser(testBot, "bot password", true)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.AddUser(testAdmin, testPassword, true)
	proxy := newTestProxy(t)
	state := filepath.Join(t.TempDir(), "state")

	// Start the bridge on a free port, which it logs.
	start := func() (*exec.Cmd, *admin) {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "duet-bridge"),
			"--homeserver", m.URL, "--room", matrixtest.Room, "--admin-user", testAdmin, "--token-file", tokenFile,
			"--state-dir", state, "--public-url", "https://"+e2eHost+"/duet", "--listen", "127.0.0.1:0")
		stderr, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewReader(stderr)
		line, err := lines.ReadString('\n')
		match := regexp.MustCompile(`address="?([0-9.:]+)`).FindStringSubmatch(line)
		if err != nil || match == nil {
			t.Fatalf("the bridge logged %q, %v", line, err)
		}
		go func() { _, _ = io.Copy(io.Discard, lines) }()
		target := &url.URL{Scheme: "http", Host: match[1]}
		proxy.target.Store(target)
		return cmd, &admin{t: t, base: target.String() + "/duet", origin: "https://" + e2eHost}
	}
	bridge, page := start()
	page.signIn()

	// Run the client with only the standard proxy and CA settings.
	key := filepath.Join(t.TempDir(), "key.pem")
	client := func(args ...string) (*exec.Cmd, *bytes.Buffer) {
		args = append([]string{args[0], "--server", "https://" + e2eHost + "/duet", "--key", key}, args[1:]...)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "duet-mail"), args...)
		cmd.Env = []string{"HTTPS_PROXY=" + proxy.url, "SSL_CERT_FILE=" + proxy.caFile, "HOME=" + bin}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		return cmd, &stderr
	}

	// Pair the key.
	pair, stderr := client("pair")
	stdout, err := pair.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := pair.Start(); err != nil {
		t.Fatal(err)
	}
	request, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("pair printed no request: %v %s", err, stderr)
	}
	page.decide("/approve", parse(t, request))
	if err := pair.Wait(); err != nil {
		t.Fatalf("pair: %v %s", err, stderr)
	}

	// Leave the client waiting, restart the bridge, and end the wait with a
	// message that arrived during the restart.
	wait, stderr := client("wait")
	var out bytes.Buffer
	wait.Stdout = &out
	if err := wait.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := bridge.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Wait(); err != nil {
		t.Fatalf("the bridge did not stop cleanly: %v", err)
	}
	m.Post(testPeer, "sent during the restart")
	bridge, page = start()
	if err := wait.Wait(); err != nil {
		t.Fatalf("wait: %v %s", err, stderr)
	}
	batch := parse(t, out.String())
	if got := duetmail.String(batch, "messages", "0", "body"); got != "sent during the restart" {
		t.Fatalf("wait printed %s", batch)
	}

	// Acknowledge it, answer it, and time out without another message.
	for _, step := range []struct {
		args []string
		code int
	}{
		{[]string{"ack", duetmail.String(batch, "cursor")}, exitOK},
		{[]string{"send", "--text", "answer"}, exitOK},
		{[]string{"wait", "--timeout", "1s"}, exitTimeout},
	} {
		cmd, stderr := client(step.args...)
		_ = cmd.Run()
		if got := cmd.ProcessState.ExitCode(); got != step.code {
			t.Fatalf("%q = %d, want %d: %s", step.args, got, step.code, stderr)
		}
	}
	if got := strings.Join(m.Bodies(testBot), ", "); got != "answer" {
		t.Fatalf("the room got %q", got)
	}

	// Revoke the key.
	page.signIn()
	page.revokeAll()
	last, _ := client("wait")
	_ = last.Run()
	if got := last.ProcessState.ExitCode(); got != exitNotPaired {
		t.Fatalf("wait with a revoked key = %d", got)
	}
	if err := bridge.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Wait(); err != nil {
		t.Fatalf("the bridge did not stop cleanly: %v", err)
	}
}
