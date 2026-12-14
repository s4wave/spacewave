package provider_spacewave

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// newTestPQSessionKey returns a post-quantum session key and its peer ID.
func newTestPQSessionKey(t *testing.T) (crypto.PrivKey, peer.ID) {
	t.Helper()
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	return peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle), pid
}

// peerKeyTestServer is a Cloud that resolves request keys through a
// reqsig.KeyCache, as the coordinator does.
type peerKeyTestServer struct {
	// t reports failures.
	t *testing.T
	// cache holds the uploaded keys.
	cache *reqsig.KeyCache
	// evictAfterUpload drops every uploaded key, as a restart would.
	evictAfterUpload bool
	// refuse answers every API request 401 invalid_signature.
	refuse bool
	// mtx guards the counters and maxHeaderBytes.
	mtx sync.Mutex
	// sends counts requests to the API route.
	sends int
	// uploads counts key bundle uploads.
	uploads int
	// maxHeaderBytes is the largest header block of an API request.
	maxHeaderBytes int
}

// ServeHTTP verifies each request with the cache and answers
// peer_key_required on a miss.
func (s *peerKeyTestServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Read the body.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Errorf("read body: %v", err)
		return
	}
	now := time.Now()

	// Verify an upload and admit its key unless the server loses it.
	if r.URL.Path == reqsig.PeerKeyBundlePath {
		key, err := reqsig.VerifyUpload(r, body, DefaultSigningEnvPrefix, now)
		if err != nil {
			s.t.Errorf("verify upload: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mtx.Lock()
		s.uploads++
		s.mtx.Unlock()
		if !s.evictAfterUpload {
			if err := s.cache.Admit(key); err != nil {
				s.t.Errorf("admit: %v", err)
			}
		}
		_, _ = w.Write(mustMarshalVT(s.t, &api.PutPeerKeyBundleResponse{}))
		return
	}

	// Verify an API request with the cache, or refuse it as told.
	s.mtx.Lock()
	s.sends++
	s.maxHeaderBytes = max(s.maxHeaderBytes, headerBlockBytes(r))
	s.mtx.Unlock()
	if s.refuse {
		writeTestCloudError(w, "invalid_signature")
		return
	}
	_, err = s.cache.Verify(r, body, DefaultSigningEnvPrefix, now)
	if errors.Is(err, reqsig.ErrPeerKeyRequired) {
		writeTestCloudError(w, reqsig.CodePeerKeyRequired)
		return
	}
	if err != nil {
		s.t.Errorf("verify %s: %v", r.URL.Path, err)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_, _ = w.Write(mustMarshalVT(s.t, &api.PutPeerKeyBundleResponse{}))
}

// writeTestCloudError writes a 401 cloud error with code.
func writeTestCloudError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"code":"` + code + `","message":"refused"}`))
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

// TestSignedHTTPClientUploadsPeerKeyBundleOnMiss checks that a post-quantum
// session sends no key headers, uploads its bundle once when the Cloud lacks
// its key, retries, and then sends by peer ID alone.
func TestSignedHTTPClientUploadsPeerKeyBundleOnMiss(t *testing.T) {
	// Serve a Cloud with an empty key cache.
	priv, pid := newTestPQSessionKey(t)
	srv := &peerKeyTestServer{t: t, cache: reqsig.NewKeyCache(0)}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	cli := NewSessionClient(http.DefaultClient, hs.URL, DefaultSigningEnvPrefix, priv, pid.String())

	// The first request misses, uploads and retries; the second hits.
	for range 2 {
		if _, err := cli.doGetBinary(context.Background(), "/api/session/status", ""); err != nil {
			t.Fatalf("doGetBinary: %v", err)
		}
	}
	if srv.sends != 3 || srv.uploads != 1 {
		t.Fatalf("sends = %d, uploads = %d, want 3 and 1", srv.sends, srv.uploads)
	}
}

// TestSignedHTTPClientStopsAfterSecondKeyMiss checks that a request whose key
// vanishes between upload and retry fails after one upload instead of
// looping.
func TestSignedHTTPClientStopsAfterSecondKeyMiss(t *testing.T) {
	// Serve a Cloud that loses every uploaded key.
	priv, pid := newTestPQSessionKey(t)
	srv := &peerKeyTestServer{t: t, cache: reqsig.NewKeyCache(0), evictAfterUpload: true}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	cli := NewSessionClient(http.DefaultClient, hs.URL, DefaultSigningEnvPrefix, priv, pid.String())

	// The request fails with ErrPeerKeyRequired after one upload, and never
	// as a 401 cloud error the session would repair by registering again.
	_, err := cli.doGetBinary(context.Background(), "/api/session/status", "")
	if !errors.Is(err, reqsig.ErrPeerKeyRequired) || clouderror.IsUnauth(err) {
		t.Fatalf("doGetBinary: %v, want ErrPeerKeyRequired", err)
	}
	if srv.sends != 2 || srv.uploads != 1 {
		t.Fatalf("sends = %d, uploads = %d, want 2 and 1", srv.sends, srv.uploads)
	}
}

// TestSignedHTTPClientUploadsOnlyOnKeyMiss checks that only a
// peer_key_required refusal makes a session upload: a post-quantum session
// refused for another reason does not, and an Ed25519 session, whose peer ID
// embeds its key, never needs to.
func TestSignedHTTPClientUploadsOnlyOnKeyMiss(t *testing.T) {
	// A post-quantum session refused with invalid_signature sends once.
	priv, pid := newTestPQSessionKey(t)
	srv := &peerKeyTestServer{t: t, cache: reqsig.NewKeyCache(0), refuse: true}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	cli := NewSessionClient(http.DefaultClient, hs.URL, DefaultSigningEnvPrefix, priv, pid.String())
	if _, err := cli.doGetBinary(context.Background(), "/api/session/status", ""); err == nil || !strings.Contains(err.Error(), "invalid_signature") {
		t.Fatalf("refused doGetBinary: %v, want invalid_signature", err)
	}
	if srv.sends != 1 || srv.uploads != 0 {
		t.Fatalf("refused: sends = %d, uploads = %d, want 1 and 0", srv.sends, srv.uploads)
	}

	// An Ed25519 session resolves from its peer ID with an empty cache.
	edPriv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	edPid, err := peer.IDFromPrivateKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	srv = &peerKeyTestServer{t: t, cache: reqsig.NewKeyCache(0)}
	hs2 := httptest.NewServer(srv)
	defer hs2.Close()
	cli = NewSessionClient(http.DefaultClient, hs2.URL, DefaultSigningEnvPrefix, edPriv, edPid.String())
	if _, err := cli.doGetBinary(context.Background(), "/api/session/status", ""); err != nil {
		t.Fatalf("ed25519 doGetBinary: %v", err)
	}
	if srv.sends != 1 || srv.uploads != 0 || srv.cache.Len() != 0 {
		t.Fatalf("ed25519: sends = %d, uploads = %d, cached = %d, want 1, 0, 0", srv.sends, srv.uploads, srv.cache.Len())
	}
}

// browserTestHeaders are the headers a browser adds to a signed fetch, with
// Cloudflare's bot and clearance cookies and 4 KB of analytics cookies.
var browserTestHeaders = map[string]string{
	"User-Agent":         "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36",
	"Accept":             "application/octet-stream",
	"Accept-Encoding":    "gzip, deflate, br, zstd",
	"Accept-Language":    "en-US,en;q=0.9",
	"Origin":             "https://spacewave.app",
	"Referer":            "https://spacewave.app/",
	"Sec-Ch-Ua":          `"Chromium";v="142", "Google Chrome";v="142", "Not_A Brand";v="99"`,
	"Sec-Ch-Ua-Mobile":   "?0",
	"Sec-Ch-Ua-Platform": `"macOS"`,
	"Sec-Fetch-Dest":     "empty",
	"Sec-Fetch-Mode":     "cors",
	"Sec-Fetch-Site":     "same-origin",
	"Priority":           "u=1, i",
	"Cookie": "__cf_bm=" + strings.Repeat("b", 172) +
		"; cf_clearance=" + strings.Repeat("c", 330) +
		"; _ga=" + strings.Repeat("a", 4000),
}

// TestSignedHTTPClientPQHeaderSize measures the header block of a request
// signed by a post-quantum session, alone and with a browser's headers and
// cookies, against Cloudflare's 16 KB limit.
func TestSignedHTTPClientPQHeaderSize(t *testing.T) {
	// Serve a Cloud that already holds the session's key.
	priv, pid := newTestPQSessionKey(t)
	cache := reqsig.NewKeyCache(0)
	key, err := reqsig.BundleRequestKey(pid, reqsig.PeerKeyBundleUpload(priv).GetKeyBundle())
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Admit(key); err != nil {
		t.Fatal(err)
	}
	srv := &peerKeyTestServer{t: t, cache: cache}
	hs := httptest.NewServer(srv)
	defer hs.Close()
	cli := NewSessionClient(http.DefaultClient, hs.URL, DefaultSigningEnvPrefix, priv, pid.String())

	// Measure a CLI request and a browser request.
	const cloudflareLimit = 16 * 1024
	for _, tc := range []struct {
		name    string
		headers map[string]string
		limit   int
	}{
		{name: "cli", limit: 6 * 1024},
		{name: "browser", headers: browserTestHeaders, limit: 12 * 1024},
	} {
		srv.maxHeaderBytes = 0
		body := mustMarshalVT(t, &api.PutPeerKeyBundleResponse{})
		if _, err := cli.doPostBinary(context.Background(), "/api/session/status", body, tc.headers, ""); err != nil {
			t.Fatalf("%s: doPostBinary: %v", tc.name, err)
		}
		t.Logf("%s request header block: %d bytes (Cloudflare limit about %d)", tc.name, srv.maxHeaderBytes, cloudflareLimit)
		if srv.maxHeaderBytes > tc.limit {
			t.Fatalf("%s request header block is %d bytes, want at most %d", tc.name, srv.maxHeaderBytes, tc.limit)
		}
	}
	if srv.uploads != 0 {
		t.Fatalf("uploads = %d, want 0 with a cached key", srv.uploads)
	}
}
