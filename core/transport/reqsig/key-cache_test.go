package reqsig

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// newTestBundleKey returns a post-quantum bundle key and its peer ID.
func newTestBundleKey(t *testing.T) (crypto.PrivKey, *peer.PeerKeyBundle, peer.ID) {
	t.Helper()
	sigPriv, kemPriv, bundle, pid, err := peer.GeneratePQIdentity(nil)
	if err != nil {
		t.Fatalf("GeneratePQIdentity: %v", err)
	}
	return peer.WrapBundlePrivKey(sigPriv, kemPriv, bundle), bundle, pid
}

// TestKeyCacheResolvesUploadedBundleKey checks that a post-quantum peer ID
// without key headers needs an upload, and resolves from the cache after it.
func TestKeyCacheResolvesUploadedBundleKey(t *testing.T) {
	// A header-less request from an unknown post-quantum peer needs its key.
	priv, bundle, pid := newTestBundleKey(t)
	cache := NewKeyCache(0)
	if _, err := cache.Resolve(http.Header{}, pid); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("Resolve before upload: %v, want ErrPeerKeyRequired", err)
	}

	// Admitting the uploaded bundle's key lets the peer ID resolve alone.
	key, err := BundleRequestKey(pid, bundle)
	if err != nil {
		t.Fatalf("BundleRequestKey: %v", err)
	}
	if err := cache.Admit(key); err != nil {
		t.Fatalf("Admit: %v", err)
	}
	got, err := cache.Resolve(http.Header{}, pid)
	if err != nil {
		t.Fatalf("Resolve after upload: %v", err)
	}
	if !got.PubKey().Equals(priv.GetPublic()) {
		t.Fatal("resolved key is not the bundle's signing key")
	}
}

// TestKeyCacheSkipsHeaderKeys checks that a header bundle resolves its own
// request's key without entering the cache, so only uploads fill it.
func TestKeyCacheSkipsHeaderKeys(t *testing.T) {
	// Resolve and admit a key from a matching header bundle.
	priv, bundle, pid := newTestBundleKey(t)
	bundleBytes, err := bundle.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set(HeaderPeerKeyBundle, base64.StdEncoding.EncodeToString(bundleBytes))
	cache := NewKeyCache(0)
	key, err := cache.Resolve(h, pid)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !key.PubKey().Equals(priv.GetPublic()) {
		t.Fatal("resolved key is not the bundle's signing key")
	}
	if err := cache.Admit(key); err != nil {
		t.Fatalf("Admit: %v", err)
	}

	// The peer ID alone still needs an upload.
	if _, err := cache.Resolve(http.Header{}, pid); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("Resolve without headers: %v, want ErrPeerKeyRequired", err)
	}
}

// TestKeyCacheRefusesForeignBundle checks that a bundle binds only the peer ID
// it hashes to, so one peer cannot install its key under another's ID.
func TestKeyCacheRefusesForeignBundle(t *testing.T) {
	// Offer the attacker's valid bundle under the victim's peer ID.
	_, _, victim := newTestBundleKey(t)
	_, attackerBundle, _ := newTestBundleKey(t)
	if _, err := BundleRequestKey(victim, attackerBundle); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("BundleRequestKey: %v, want ErrInvalidSignature", err)
	}

	// A header bundle for another peer ID is refused the same way.
	bundleBytes, err := attackerBundle.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set(HeaderPeerKeyBundle, base64.StdEncoding.EncodeToString(bundleBytes))
	cache := NewKeyCache(0)
	if _, err := cache.Resolve(h, victim); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("Resolve: %v, want ErrInvalidSignature", err)
	}
	if cache.Len() != 0 {
		t.Fatalf("cache holds %d keys, want 0", cache.Len())
	}
}

// TestKeyCacheSkipsEmbeddedKeys checks that an Ed25519 peer ID resolves from
// itself, with or without a key header, and never enters the cache.
func TestKeyCacheSkipsEmbeddedKeys(t *testing.T) {
	// Resolve an Ed25519 peer with no headers and with a matching key header.
	priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubBytes, err := crypto.MarshalPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	withHeader := http.Header{}
	withHeader.Set(HeaderPeerPubKey, base64.StdEncoding.EncodeToString(pubBytes))
	cache := NewKeyCache(0)
	for _, h := range []http.Header{{}, withHeader} {
		key, err := cache.Resolve(h, pid)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if !key.PubKey().Equals(pub) {
			t.Fatal("resolved key is not the embedded key")
		}
		if err := cache.Admit(key); err != nil {
			t.Fatalf("Admit: %v", err)
		}
	}
	if cache.Len() != 0 {
		t.Fatalf("cache holds %d keys, want 0", cache.Len())
	}
}

// TestKeyCacheEvictsLeastRecentlyUsed checks the cache bound and that a
// lookup keeps an entry recent.
func TestKeyCacheEvictsLeastRecentlyUsed(t *testing.T) {
	// Fill a two-entry cache, touch the first, then add a third.
	cache := NewKeyCache(2)
	pids := make([]peer.ID, 3)
	for i := range pids {
		_, bundle, pid := newTestBundleKey(t)
		pids[i] = pid
		key, err := BundleRequestKey(pid, bundle)
		if err != nil {
			t.Fatal(err)
		}
		if err := cache.Admit(key); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if _, err := cache.Resolve(http.Header{}, pids[0]); err != nil {
				t.Fatalf("Resolve first: %v", err)
			}
		}
	}

	// The untouched second entry is the one evicted.
	if cache.Len() != 2 {
		t.Fatalf("cache holds %d keys, want 2", cache.Len())
	}
	if _, err := cache.Resolve(http.Header{}, pids[1]); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("Resolve second: %v, want ErrPeerKeyRequired", err)
	}
	for _, pid := range []peer.ID{pids[0], pids[2]} {
		if _, err := cache.Resolve(http.Header{}, pid); err != nil {
			t.Fatalf("Resolve %s: %v", pid, err)
		}
	}
}

// TestSetPeerKeyHeadersOmitsBundleKey checks that a bundle travels without a
// second copy of its signing key, and that a compact signer sends neither.
func TestSetPeerKeyHeadersOmitsBundleKey(t *testing.T) {
	// The full form carries only the bundle.
	priv, _, pid := newTestBundleKey(t)
	h := http.Header{}
	if err := SetPeerKeyHeaders(h, priv); err != nil {
		t.Fatal(err)
	}
	if h.Get(HeaderPeerKeyBundle) == "" || h.Get(HeaderPeerPubKey) != "" {
		t.Fatalf("headers = %v, want the bundle alone", h)
	}
	if _, err := ResolveRequestPubKey(h, pid, nil); err != nil {
		t.Fatalf("ResolveRequestPubKey: %v", err)
	}

	// The compact form carries none and the upload carries the bundle.
	h = http.Header{}
	if err := SetCompactPeerKeyHeaders(h, priv); err != nil {
		t.Fatal(err)
	}
	if len(h) != 0 {
		t.Fatalf("compact headers = %v, want none", h)
	}
	upload := PeerKeyBundleUpload(priv)
	if upload == nil || !pid.MatchesBundle(upload.GetKeyBundle()) {
		t.Fatal("expected an upload of the key's bundle")
	}
}

// signCompactRequest builds a compact-header signed HTTP request for tests.
func signCompactRequest(t *testing.T, priv crypto.PrivKey, pid peer.ID, path string, body []byte, env string, now time.Time) *http.Request {
	// Hash the body and sign the canonical SigningPayload.
	t.Helper()
	sum := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(sum[:])
	ts := now.UnixMilli()
	payload, err := (&api.SigningPayload{
		EnvPrefix:     env,
		Method:        http.MethodPost,
		Path:          path,
		TimestampMs:   ts,
		ContentLength: int64(len(body)),
		BodyHashHex:   bodyHash,
	}).MarshalVT()
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	sig, err := priv.Sign(payload)
	if err != nil {
		t.Fatalf("sign payload: %v", err)
	}

	// Attach compact signing headers without key headers.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://spacewave.app"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Peer-ID", pid.String())
	req.Header.Set("X-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Sw-Hash", bodyHash)
	req.Header.Set("X-Signature", base64.StdEncoding.EncodeToString(sig))
	return req
}

// TestKeyCacheVerifyWithBodyBundle checks that a post-quantum request carrying
// its PeerKeyBundle in the body verifies without touching the cache, falls back
// when the body bundle is absent, and refuses mismatched bundles or headers.
func TestKeyCacheVerifyWithBodyBundle(t *testing.T) {
	// A compact request with its own body bundle verifies and leaves the cache empty.
	const env = "test-body-bundle"
	now := time.Now()
	priv, bundle, pid := newTestBundleKey(t)
	otherPriv, otherBundle, _ := newTestBundleKey(t)
	body, err := (&api.SignalTicketRequest{KeyBundle: bundle}).MarshalVT()
	if err != nil {
		t.Fatalf("marshal signal ticket request: %v", err)
	}
	cache := NewKeyCache(0)
	req := signCompactRequest(t, priv, pid, "/api/signal/ticket", body, env, now)
	got, err := cache.VerifyWithBodyBundle(req, body, env, now, bundle)
	if err != nil {
		t.Fatalf("VerifyWithBodyBundle: %v", err)
	}
	if got != pid {
		t.Fatalf("verified peer = %s, want %s", got, pid)
	}
	if cache.Len() != 0 {
		t.Fatalf("cache holds %d entries after body bundle, want 0", cache.Len())
	}

	// Without a body bundle, an uncached PQ peer still reports ErrPeerKeyRequired.
	if _, err := cache.VerifyWithBodyBundle(req, body, env, now, nil); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("nil bundle: %v, want ErrPeerKeyRequired", err)
	}
	if _, err := cache.VerifyWithBodyBundle(req, body, env, now, &peer.PeerKeyBundle{}); !errors.Is(err, ErrPeerKeyRequired) {
		t.Fatalf("empty bundle: %v, want ErrPeerKeyRequired", err)
	}

	// A bundle belonging to another peer is refused.
	if _, err := cache.VerifyWithBodyBundle(req, body, env, now, otherBundle); err == nil {
		t.Fatal("other peer's bundle verified")
	}

	// A disagreeing X-Peer-PubKey or X-Peer-Key-Bundle header alongside a valid
	// body bundle is refused, while an agreeing X-Peer-Key-Bundle header passes.
	otherPubBytes, err := crypto.MarshalPublicKey(otherPriv.GetPublic())
	if err != nil {
		t.Fatalf("marshal other pubkey: %v", err)
	}
	reqWithConflict := signCompactRequest(t, priv, pid, "/api/signal/ticket", body, env, now)
	reqWithConflict.Header.Set(HeaderPeerPubKey, base64.StdEncoding.EncodeToString(otherPubBytes))
	if _, err := cache.VerifyWithBodyBundle(reqWithConflict, body, env, now, bundle); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("conflicting header pubkey: %v, want ErrInvalidSignature", err)
	}
	otherBundleBytes, err := otherBundle.MarshalVT()
	if err != nil {
		t.Fatalf("marshal other bundle: %v", err)
	}
	reqWithConflictBundle := signCompactRequest(t, priv, pid, "/api/signal/ticket", body, env, now)
	reqWithConflictBundle.Header.Set(HeaderPeerKeyBundle, base64.StdEncoding.EncodeToString(otherBundleBytes))
	if _, err := cache.VerifyWithBodyBundle(reqWithConflictBundle, body, env, now, bundle); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("conflicting header bundle: %v, want ErrInvalidSignature", err)
	}
	bundleBytes, err := bundle.MarshalVT()
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	reqWithMatchingBundle := signCompactRequest(t, priv, pid, "/api/signal/ticket", body, env, now)
	reqWithMatchingBundle.Header.Set(HeaderPeerKeyBundle, base64.StdEncoding.EncodeToString(bundleBytes))
	if _, err := cache.VerifyWithBodyBundle(reqWithMatchingBundle, body, env, now, bundle); err != nil {
		t.Fatalf("matching header bundle: %v", err)
	}

	// A stale timestamp fails with ErrTimeOutOfRange before bundle verification.
	stale := signCompactRequest(t, priv, pid, "/api/signal/ticket", body, env, now.Add(-10*time.Minute))
	if _, err := cache.VerifyWithBodyBundle(stale, body, env, now, otherBundle); !errors.Is(err, ErrTimeOutOfRange) {
		t.Fatalf("stale body bundle: %v, want ErrTimeOutOfRange", err)
	}
}
