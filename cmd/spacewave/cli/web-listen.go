//go:build !js

package spacewave_cli

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// WebBridge serves a loopback-only HTTP landing page and an origin/token-guarded
// WebSocket-to-SRPC bridge directly to the running daemon's ResourceService invoker.
type WebBridge struct {
	// le logs HTTP listener startup and rejected upgrades.
	le *logrus.Entry
	// listenAddr is the requested loopback host:port bind address.
	listenAddr string
	// token is the per-start 256-bit hex session token.
	token string
	// invoker handles incoming SRPC calls over upgraded WebSocket streams.
	invoker srpc.Invoker
	// ln is the bound TCP listener once Start succeeds.
	ln net.Listener
	// srv is the HTTP server serving /, /healthz, and /ws.
	srv *http.Server
	// cancel ends the open requests, including the WebSocket clients that
	// http.Server.Shutdown neither tracks nor closes.
	cancel context.CancelFunc
	// clientsMtx orders the admission of a WebSocket client with closing.
	clientsMtx sync.Mutex
	// closing refuses further WebSocket clients.
	closing bool
	// clients counts the WebSocket clients being served.
	clients sync.WaitGroup
	// closeOnce joins concurrent Close calls on the result closeErr.
	closeOnce sync.Once
	closeErr  error
}

// ValidateLoopbackListenAddr verifies addr binds strictly to a loopback host
// (127.0.0.1, ::1, or localhost) so untrusted network peers cannot reach the bridge.
func ValidateLoopbackListenAddr(addr string) error {
	// Parse host:port and accept only localhost or a loopback IP address.
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return errors.Wrapf(err, "invalid --web-listen address %q (want 127.0.0.1:<port>)", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.Errorf("--web-listen %q refused: must bind to loopback (127.0.0.1 or ::1)", addr)
	}
	return nil
}

// NewWebBridge constructs a loopback WebBridge with a fresh 256-bit random session token.
func NewWebBridge(le *logrus.Entry, listenAddr string, invoker srpc.Invoker) (*WebBridge, error) {
	// Enforce loopback-only binding and require a non-nil SRPC invoker.
	if err := ValidateLoopbackListenAddr(listenAddr); err != nil {
		return nil, err
	}
	if invoker == nil {
		return nil, errors.New("web bridge requires a non-nil SRPC invoker")
	}
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}

	// Mint a 256-bit random hex session token for authenticating local browser tabs.
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, errors.Wrap(err, "mint web bridge session token")
	}
	return &WebBridge{
		le:         le,
		listenAddr: strings.TrimSpace(listenAddr),
		token:      hex.EncodeToString(raw[:]),
		invoker:    invoker,
	}, nil
}

// Token returns the per-start session token required on /ws upgrades.
func (b *WebBridge) Token() string { return b.token }

// Addr returns the bound listener address after Start succeeds.
func (b *WebBridge) Addr() string {
	if b.ln == nil {
		return ""
	}
	return b.ln.Addr().String()
}

// LaunchURL returns the authenticated local browser URL for this WebBridge.
func (b *WebBridge) LaunchURL() string {
	return "http://" + b.Addr() + "/?token=" + b.token
}

// Start binds the loopback TCP listener and serves HTTP/WS requests until ctx ends.
func (b *WebBridge) Start(ctx context.Context) error {
	// Bind the loopback TCP listener before constructing the HTTP server.
	ln, err := net.Listen("tcp", b.listenAddr)
	if err != nil {
		return errors.Wrapf(err, "listen --web-listen %q", b.listenAddr)
	}
	b.ln = ln

	// Mount /healthz, /, and the origin/token-guarded /ws SRPC bridge.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", b.handleHealth)
	mux.HandleFunc("/", b.handleIndex)
	mux.HandleFunc("/ws", b.handleWS)
	clientCtx, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	b.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return clientCtx },
	}

	// Serve until ctx ends or Close.
	context.AfterFunc(clientCtx, func() { _ = b.Close() })
	go func() {
		if serveErr := b.srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			b.le.WithError(serveErr).Warn("web bridge server exited")
		}
	}()
	return nil
}

// Close shuts down the HTTP server, closes its listener and disconnects the
// WebSocket clients. It returns once none is served anymore.
func (b *WebBridge) Close() error {
	if b.srv == nil {
		return nil
	}
	b.closeOnce.Do(func() {
		// Refuse new clients and end the ones being served.
		b.clientsMtx.Lock()
		b.closing = true
		b.clientsMtx.Unlock()
		b.cancel()

		// Stop the server, then join the clients it handed over.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		b.closeErr = b.srv.Shutdown(ctx)
		b.clients.Wait()
	})
	return b.closeErr
}

// admitClient counts a WebSocket client unless the bridge is closing.
func (b *WebBridge) admitClient() bool {
	b.clientsMtx.Lock()
	defer b.clientsMtx.Unlock()
	if !b.closing {
		b.clients.Add(1)
	}
	return !b.closing
}

// handleHealth responds 200 OK for readiness probes.
func (b *WebBridge) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}

// handleIndex serves a minimal authenticated loopback landing page.
func (b *WebBridge) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !b.checkToken(r) {
		http.Error(w, "unauthorized: valid session token required", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, "<!doctype html><meta charset=\"utf-8\"><title>Spacewave Local Bridge</title><p>Spacewave daemon SRPC WebSocket bridge ready on /ws.</p>")
}

// handleWS validates Origin and session token before upgrading to SRPC over WebSocket.
func (b *WebBridge) handleWS(w http.ResponseWriter, r *http.Request) {
	// Reject cross-origin browser requests before checking credentials.
	if !isAllowedLoopbackOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden: non-loopback origin", http.StatusForbidden)
		return
	}
	if !b.checkToken(r) {
		http.Error(w, "unauthorized: invalid session token", http.StatusUnauthorized)
		return
	}
	if !b.admitClient() {
		http.Error(w, "unavailable: the daemon is stopping", http.StatusServiceUnavailable)
		return
	}
	defer b.clients.Done()

	// Upgrade to WebSocket and serve multiplexed SRPC over the net.Conn wrapper.
	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	netConn := &webSocketConn{Conn: websocket.NetConn(r.Context(), wsConn, websocket.MessageBinary), ws: wsConn}
	defer func() { _ = netConn.Close() }()
	mc, mcErr := srpc.NewMuxedConn(netConn, false, nil)
	if mcErr != nil {
		return
	}
	_ = srpc.NewServer(b.invoker).AcceptMuxedConn(r.Context(), mc)
}

// webSocketConn is the net.Conn of a WebSocket that closes without the closing
// handshake, in which a client that never answers holds Close up for seconds.
type webSocketConn struct {
	net.Conn
	ws *websocket.Conn
}

// Close drops the connection.
func (c *webSocketConn) Close() error {
	return c.ws.CloseNow()
}

// checkToken verifies the session token from ?token= or Authorization: Bearer in constant time.
func (b *WebBridge) checkToken(r *http.Request) bool {
	got := strings.TrimSpace(r.URL.Query().Get("token"))
	if got == "" {
		if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
			got = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}
	if len(got) != len(b.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(b.token)) == 1
}

// isAllowedLoopbackOrigin reports whether origin is empty or points strictly to a loopback host.
func isAllowedLoopbackOrigin(origin string) bool {
	// Allow empty Origin (same-origin / non-browser) or strictly loopback origins.
	trimmed := strings.TrimSpace(origin)
	if trimmed == "" {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
