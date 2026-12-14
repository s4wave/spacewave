package transport

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// keyCacheServer is a signed-request server holding post-quantum keys only
// from uploads, as the Cloud does. It answers a miss with 401
// peer_key_required and every other verified request with a ticket.
type keyCacheServer struct {
	t     *testing.T
	env   string
	cache *reqsig.KeyCache
	// uploadStatus, when nonzero, answers the next upload with this status.
	uploadStatus int
	// evict drops each key right after its upload.
	evict bool
	// missBarrier, when set, holds each miss until it is released.
	missBarrier *sync.WaitGroup

	mtx       sync.Mutex
	sends     int
	misses    int
	uploads   int
	maxHeader int
}

// ServeHTTP serves PeerKeyBundlePath and every other path as a ticket.
func (s *keyCacheServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Errorf("read body: %v", err)
		return
	}
	now := time.Now()
	if r.URL.Path == reqsig.PeerKeyBundlePath {
		s.serveUpload(w, r, body, now)
		return
	}

	// Record the request and its header block.
	s.mtx.Lock()
	s.sends++
	s.maxHeader = max(s.maxHeader, headerBlockBytes(r))
	s.mtx.Unlock()
	if r.Header.Get(reqsig.HeaderPeerKeyBundle) != "" {
		s.t.Errorf("request carries %s", reqsig.HeaderPeerKeyBundle)
	}

	// Verify through the cache, holding a miss at the barrier.
	_, err = s.cache.Verify(r, body, s.env, now)
	if errors.Is(err, reqsig.ErrPeerKeyRequired) {
		s.mtx.Lock()
		s.misses++
		s.mtx.Unlock()
		if s.missBarrier != nil {
			s.missBarrier.Done()
			s.missBarrier.Wait()
		}
		writeTestError(w, http.StatusUnauthorized, &api.ErrorResponse{Code: reqsig.CodePeerKeyRequired})
		return
	}
	if err != nil {
		writeTestError(w, http.StatusUnauthorized, &api.ErrorResponse{Code: "invalid_signature"})
		return
	}
	data, _ := (&api.SignalTicketResponse{Token: "ticket"}).MarshalVT()
	_, _ = w.Write(data)
}

// serveUpload verifies and admits an upload unless told to refuse it.
func (s *keyCacheServer) serveUpload(w http.ResponseWriter, r *http.Request, body []byte, now time.Time) {
	s.mtx.Lock()
	s.uploads++
	status := s.uploadStatus
	s.uploadStatus = 0
	s.mtx.Unlock()
	switch status {
	case http.StatusTooManyRequests:
		writeTestError(w, status, &api.ErrorResponse{Code: "rate_limited", Retryable: true, RetryAfterSeconds: 1})
		return
	case http.StatusUnauthorized:
		writeTestError(w, status, &api.ErrorResponse{Code: "unknown_session", Message: "Session not found"})
		return
	case 0:
	default:
		writeTestError(w, status, &api.ErrorResponse{Code: "invalid_peer_id"})
		return
	}
	key, err := reqsig.VerifyUpload(r, body, s.env, now)
	if err != nil {
		s.t.Errorf("verify upload: %v", err)
		writeTestError(w, http.StatusUnauthorized, &api.ErrorResponse{Code: "invalid_signature"})
		return
	}
	if !s.evict {
		if err := s.cache.Admit(key); err != nil {
			s.t.Errorf("admit: %v", err)
		}
	}
	data, _ := (&api.PutPeerKeyBundleResponse{}).MarshalVT()
	_, _ = w.Write(data)
}

// counts returns the sends, misses and uploads served.
func (s *keyCacheServer) counts() (int, int, int) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.sends, s.misses, s.uploads
}

// writeTestError writes a JSON ErrorResponse with status.
func writeTestError(w http.ResponseWriter, status int, resp *api.ErrorResponse) {
	data, _ := resp.MarshalJSON()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// headerBlockBytes is the size of r's HTTP/1.1 request line and header block,
// the bytes Cloudflare's header limit counts.
func headerBlockBytes(r *http.Request) int {
	var b bytes.Buffer
	b.WriteString(r.Method + " " + r.URL.RequestURI() + " HTTP/1.1\r\n")
	b.WriteString("Host: " + r.Host + "\r\n")
	_ = r.Header.Write(&b)
	b.WriteString("\r\n")
	return b.Len()
}

// newTestBundleKey returns a post-quantum bundle key and its peer ID.
func newTestBundleKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatal(err)
	}
	return peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle), pid
}

// maxCompactHeaderBytes bounds the header block of a compact post-quantum
// request: the ML-DSA-65 signature is 3309 bytes, 4412 in base64.
const maxCompactHeaderBytes = 6 << 10

// TestAcquireSignalTicketUploadsKeyOnMiss checks that a post-quantum peer
// asks for a signal ticket by peer ID alone, uploads its bundle once when the
// server lacks its key, and gets later tickets without an upload.
func TestAcquireSignalTicketUploadsKeyOnMiss(t *testing.T) {
	const env = "test-signaling"
	priv, pid := newTestBundleKey(t)
	srv := &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0)}
	server := httptest.NewServer(srv)
	t.Cleanup(server.Close)

	var uploads reqsig.KeyUploader
	for range 2 {
		if _, err := acquireSignalTicket(t.Context(), server.URL, priv, pid, env, &serverClock{}, &uploads); err != nil {
			t.Fatalf("acquire ticket: %v", err)
		}
	}
	sends, misses, uploaded := srv.counts()
	if sends != 3 || misses != 1 || uploaded != 1 {
		t.Fatalf("sends, misses, uploads = %d, %d, %d; want 3, 1, 1", sends, misses, uploaded)
	}
	if srv.maxHeader > maxCompactHeaderBytes {
		t.Fatalf("header block = %d bytes, want at most %d", srv.maxHeader, maxCompactHeaderBytes)
	}
	t.Logf("ticket header block: %d bytes", srv.maxHeader)
}

// TestDoSignedHTTPRequestSharesUploads checks that concurrent requests that
// all miss the key cache share one upload, as a burst does after a server
// restart.
func TestDoSignedHTTPRequestSharesUploads(t *testing.T) {
	const env = "test-signaling"
	const n = 8
	priv, pid := newTestBundleKey(t)
	var barrier sync.WaitGroup
	barrier.Add(n)
	srv := &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0), missBarrier: &barrier}
	server := httptest.NewServer(srv)
	t.Cleanup(server.Close)

	// Send n requests that all miss before any upload completes.
	var uploads reqsig.KeyUploader
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			body := []byte("pair")
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/pair", bytes.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := DoSignedHTTPRequest(http.DefaultClient, &uploads, server.URL+reqsig.PeerKeyBundlePath, req, body, priv, pid, env)
			if err != nil {
				t.Errorf("send: %v", err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d", resp.StatusCode)
			}
		})
	}
	wg.Wait()
	sends, misses, uploaded := srv.counts()
	if sends != 2*n || misses != n || uploaded != 1 {
		t.Fatalf("sends, misses, uploads = %d, %d, %d; want %d, %d, 1", sends, misses, uploaded, 2*n, n)
	}
}

// TestDoSignedHTTPRequestKeyUploadFailures checks that a rate limited upload
// is resent, that a refused upload and a second miss return errors that carry
// no HTTP status, so the caller does not repair its credential, and that a
// refused upload never reports the server's code as a cloud error.
func TestDoSignedHTTPRequestKeyUploadFailures(t *testing.T) {
	const env = "test-signaling"
	priv, pid := newTestBundleKey(t)
	send := func(srv *keyCacheServer) error {
		server := httptest.NewServer(srv)
		defer server.Close()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/pair", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := DoSignedHTTPRequest(http.DefaultClient, nil, server.URL+reqsig.PeerKeyBundlePath, req, nil, priv, pid, env)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	var statusErr interface{ StatusCode() int }

	// A rate limited upload is resent after the delay.
	srv := &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0), uploadStatus: http.StatusTooManyRequests}
	if err := send(srv); err != nil {
		t.Fatalf("rate limited upload: %v", err)
	}
	if sends, _, uploaded := srv.counts(); sends != 2 || uploaded != 2 {
		t.Fatalf("rate limited: sends, uploads = %d, %d; want 2, 2", sends, uploaded)
	}

	// A refused upload is not resent and reports no status.
	srv = &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0), uploadStatus: http.StatusBadRequest}
	err := send(srv)
	if !errors.Is(err, reqsig.ErrPeerKeyUploadRefused) || errors.As(err, &statusErr) {
		t.Fatalf("refused upload: err = %v", err)
	}
	if sends, _, uploaded := srv.counts(); sends != 1 || uploaded != 1 {
		t.Fatalf("refused: sends, uploads = %d, %d; want 1, 1", sends, uploaded)
	}

	// A server that drops the key misses twice and stops.
	srv = &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0), evict: true}
	err = send(srv)
	if !errors.Is(err, reqsig.ErrPeerKeyRequired) || errors.As(err, &statusErr) {
		t.Fatalf("second miss: err = %v", err)
	}
	if sends, _, uploaded := srv.counts(); sends != 2 || uploaded != 1 {
		t.Fatalf("second miss: sends, uploads = %d, %d; want 2, 1", sends, uploaded)
	}
}

// TestDoSignedHTTPRequestReturnsUnauthorizedUpload checks that an upload the
// server refuses with 401, as the Cloud refuses a peer that is not a
// registered Session, reaches the caller as that 401 response, so the
// caller's credential repair runs as it would for its own request, and that
// the request is not sent again.
func TestDoSignedHTTPRequestReturnsUnauthorizedUpload(t *testing.T) {
	const env = "test-signaling"
	priv, pid := newTestBundleKey(t)
	srv := &keyCacheServer{t: t, env: env, cache: reqsig.NewKeyCache(0), uploadStatus: http.StatusUnauthorized}
	server := httptest.NewServer(srv)
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/pair", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := DoSignedHTTPRequest(http.DefaultClient, nil, server.URL+reqsig.PeerKeyBundlePath, req, nil, priv, pid, env)
	if err != nil {
		t.Fatalf("unregistered upload: err = %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	ce := clouderror.ParseResponse(resp, body)
	if resp.StatusCode != http.StatusUnauthorized || !clouderror.IsUnauth(ce) || ce.Code != "unknown_session" {
		t.Fatalf("unregistered upload: status %d, %v", resp.StatusCode, ce)
	}
	if sends, _, uploaded := srv.counts(); sends != 1 || uploaded != 1 {
		t.Fatalf("unregistered: sends, uploads = %d, %d; want 1, 1", sends, uploaded)
	}
}
