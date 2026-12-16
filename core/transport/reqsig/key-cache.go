package reqsig

import (
	"container/list"
	"net/http"
	"sync"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// PeerKeyBundlePath is the route a signer uploads its PeerKeyBundle to with a
// PutPeerKeyBundleRequest body.
const PeerKeyBundlePath = "/api/peer/key-bundle"

// PeerKeyBundleBodyLimit bounds an upload body. An ML-DSA-65 bundle with an
// ML-KEM key and its signature marshals to about 6.5 KB.
const PeerKeyBundleBodyLimit = 16 << 10

// CodePeerKeyRequired is the error code of the 401 response to a request
// signed by a post-quantum peer whose key the server does not hold. The
// client uploads its bundle to PeerKeyBundlePath and retries once.
const CodePeerKeyRequired = "peer_key_required"

// ErrPeerKeyRequired reports a request from a peer ID that embeds no key,
// carrying no key headers, whose key the KeyCache does not hold.
var ErrPeerKeyRequired = errors.New("peer key required")

// ErrInvalidKeyBundle reports a PeerKeyBundlePath upload whose peer ID or
// body does not decode. The server answers 400 CodeInvalidKeyBundle.
var ErrInvalidKeyBundle = errors.New("invalid peer key bundle upload")

// CodeInvalidKeyBundle is the error code of the 400 response to an upload
// that does not decode.
const CodeInvalidKeyBundle = "invalid_key_bundle"

// DefaultKeyCacheEntries bounds a KeyCache by default. An ML-DSA-65 key
// marshals to about 1.95 KB, so a full cache holds about 8 MB.
const DefaultKeyCacheEntries = 4096

// KeyCache holds the signing keys of post-quantum peers that uploaded their
// bundles, so later requests name the signer by peer ID alone. It is a
// bounded LRU in memory: an eviction or a restart costs the peer one upload.
// It stores marshaled keys and parses one per lookup, because a parsed
// ML-DSA-65 key is many times larger.
//
// Invariant: every entry maps a peer ID to the key that peer ID commits to.
// Entries enter only through Admit of a RequestKey from BundleRequestKey,
// after the upload carrying the bundle verified under its key. A key that
// arrived in request headers verifies that request and is not cached, so
// only the upload route, behind the server's rate limit, can evict an entry.
type KeyCache struct {
	// limit bounds the number of entries.
	limit int
	// mtx guards order and entries.
	mtx sync.Mutex
	// order lists *keyCacheEntry from most to least recently used.
	order *list.List
	// entries indexes order by peer ID.
	entries map[peer.ID]*list.Element
}

// keyCacheEntry is one cached key.
type keyCacheEntry struct {
	// pid is the peer ID.
	pid peer.ID
	// pubBytes is the marshaled signing key.
	pubBytes []byte
}

// NewKeyCache constructs a KeyCache holding at most limit keys, or
// DefaultKeyCacheEntries when limit is not positive.
func NewKeyCache(limit int) *KeyCache {
	if limit <= 0 {
		limit = DefaultKeyCacheEntries
	}
	return &KeyCache{
		limit:   limit,
		order:   list.New(),
		entries: make(map[peer.ID]*list.Element),
	}
}

// Resolve returns the key that must verify a request signed by pid: from the
// key headers of h when present, from pid when it embeds its key, or from the
// cache. A peer ID embedding no key, with no key headers and no cache entry,
// returns ErrPeerKeyRequired. A nil cache holds nothing. Header failures
// return the errors of ResolveRequestPubKey.
func (c *KeyCache) Resolve(h http.Header, pid peer.ID) (*RequestKey, error) {
	// Resolve and tie a key carried in the headers.
	if h.Get(HeaderPeerKeyBundle) != "" || h.Get(HeaderPeerPubKey) != "" {
		pub, err := ResolveRequestPubKey(h, pid, nil)
		if err != nil {
			return nil, err
		}
		return &RequestKey{pid: pid, pub: pub}, nil
	}

	// Take a key the peer ID embeds.
	if embedsKey(pid) {
		pub, err := pid.ExtractPublicKey()
		if err != nil {
			return nil, err
		}
		return &RequestKey{pid: pid, pub: pub}, nil
	}

	// Look the key up in the cache.
	pub, err := c.get(pid)
	if err != nil {
		return nil, err
	}
	return &RequestKey{pid: pid, pub: pub}, nil
}

// Admit caches key after the upload it came with verified under it. Only a
// key from BundleRequestKey is cached; Admit ignores any other.
func (c *KeyCache) Admit(key *RequestKey) error {
	// Skip keys that need no entry.
	if c == nil || key == nil || !key.cacheable {
		return nil
	}
	pubBytes, err := crypto.MarshalPublicKey(key.pub)
	if err != nil {
		return errors.Wrap(err, "marshal peer key")
	}

	// Refresh an entry, or insert one and evict the least recently used.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if el, ok := c.entries[key.pid]; ok {
		el.Value.(*keyCacheEntry).pubBytes = pubBytes
		c.order.MoveToFront(el)
		return nil
	}
	c.entries[key.pid] = c.order.PushFront(&keyCacheEntry{pid: key.pid, pubBytes: pubBytes})
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.entries, oldest.Value.(*keyCacheEntry).pid)
	}
	return nil
}

// Verify returns the peer whose key signed r with body near now for env,
// resolving the key as Resolve does. A post-quantum peer ID sent with no key
// headers and no cache entry returns ErrPeerKeyRequired; the server answers
// 401 CodePeerKeyRequired before running the handler.
func (c *KeyCache) Verify(r *http.Request, body []byte, env string, now time.Time) (peer.ID, error) {
	return VerifyWithResolver(r, body, env, now, cacheResolver{c})
}

// VerifyWithBodyBundle verifies r with body near now for env using bundle when
// non-empty, otherwise resolving the signer's key through c as Verify does.
// When bundle is non-empty, timestamp, body hash, and signature syntax are
// checked before running bundle verification, any key header on r must agree
// with its signing key, and the key is never cached in c.
func (c *KeyCache) VerifyWithBodyBundle(
	r *http.Request,
	body []byte,
	env string,
	now time.Time,
	bundle *peer.PeerKeyBundle,
) (peer.ID, error) {
	// Fall back to header, inline, or cached key resolution when no body bundle arrived.
	if bundle == nil || bundle.SizeVT() == 0 {
		return c.Verify(r, body, env, now)
	}

	// Validate the peer ID, timestamp, body hash, and signature encoding before
	// spending post-quantum verification work on the body bundle.
	pid, err := peer.IDB58Decode(r.Header.Get("X-Peer-ID"))
	if err != nil {
		return "", err
	}
	payload, signature, err := prepareVerifyPayload(r, body, env, now)
	if err != nil {
		return "", err
	}

	// Bind the body bundle to X-Peer-ID and check any key headers for agreement.
	pub, err := bundleKeyFor(pid, bundle)
	if err != nil {
		return "", err
	}
	if r.Header.Get(HeaderPeerKeyBundle) != "" || r.Header.Get(HeaderPeerPubKey) != "" {
		headerPub, err := ResolveRequestPubKey(r.Header, pid, nil)
		if err != nil {
			return "", err
		}
		if !headerPub.Equals(pub) {
			return "", ErrInvalidSignature
		}
	}

	// Verify the request signature under the bundle's signing key without caching it.
	if ok, err := pub.Verify(payload, signature); err != nil || !ok {
		return "", ErrInvalidSignature
	}
	return pid, nil
}

// VerifyUpload verifies a signed PutPeerKeyBundleRequest r with body, signed
// near now for env, and returns the uploaded bundle's key for Admit. The
// bundle must hash to the X-Peer-ID of r and its key must have signed r. The
// caller gates uploads before calling (each costs up to two signature
// verifications) and decides whether the peer may hold an entry before
// admitting, since an admission may evict another peer's entry. An upload
// that does not decode returns ErrInvalidKeyBundle.
func VerifyUpload(r *http.Request, body []byte, env string, now time.Time) (*RequestKey, error) {
	// Bind the uploaded bundle to the claimed peer ID.
	pid, err := peer.IDB58Decode(r.Header.Get("X-Peer-ID"))
	if err != nil {
		return nil, errors.Wrap(ErrInvalidKeyBundle, err.Error())
	}
	req := &api.PutPeerKeyBundleRequest{}
	if err := req.UnmarshalVT(body); err != nil {
		return nil, errors.Wrap(ErrInvalidKeyBundle, err.Error())
	}
	key, err := BundleRequestKey(pid, req.GetKeyBundle())
	if err != nil {
		return nil, err
	}

	// Require the bundle's key to have signed the upload.
	if _, err := VerifyWithResolver(r, body, env, now, fixedResolver{key.pub}); err != nil {
		return nil, err
	}
	return key, nil
}

// Len returns the number of cached keys.
func (c *KeyCache) Len() int {
	if c == nil {
		return 0
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.order.Len()
}

// get returns the cached key of pid, marking it recently used, or
// ErrPeerKeyRequired.
func (c *KeyCache) get(pid peer.ID) (crypto.PubKey, error) {
	// Copy the marshaled key out under the lock.
	if c == nil {
		return nil, ErrPeerKeyRequired
	}
	c.mtx.Lock()
	el, ok := c.entries[pid]
	var pubBytes []byte
	if ok {
		c.order.MoveToFront(el)
		pubBytes = el.Value.(*keyCacheEntry).pubBytes
	}
	c.mtx.Unlock()
	if !ok {
		return nil, ErrPeerKeyRequired
	}

	// Parse it outside the lock.
	pub, err := crypto.UnmarshalPublicKey(pubBytes)
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal cached peer key")
	}
	return pub, nil
}

// cacheResolver resolves signing keys from a KeyCache for VerifyWithResolver.
// Key headers on the request take precedence over it.
type cacheResolver struct {
	// c is the cache, possibly nil.
	c *KeyCache
}

// ResolveBundle holds no bundles.
func (cacheResolver) ResolveBundle(peer.ID) (*peer.PeerKeyBundle, error) {
	return nil, peer.ErrNoPublicKey
}

// ResolveSigningKey returns the key id embeds, or the cached key of id.
func (r cacheResolver) ResolveSigningKey(id peer.ID) (crypto.PubKey, error) {
	if embedsKey(id) {
		return id.ExtractPublicKey()
	}
	return r.c.get(id)
}

// ResolveKEMKey holds no KEM keys.
func (cacheResolver) ResolveKEMKey(peer.ID) (crypto.KemPubKey, error) {
	return nil, peer.ErrNoKemKey
}

// fixedResolver resolves every peer to one key already bound to the peer.
type fixedResolver struct {
	// pub is the signing key.
	pub crypto.PubKey
}

// ResolveBundle holds no bundles.
func (fixedResolver) ResolveBundle(peer.ID) (*peer.PeerKeyBundle, error) {
	return nil, peer.ErrNoPublicKey
}

// ResolveSigningKey returns the fixed key.
func (r fixedResolver) ResolveSigningKey(peer.ID) (crypto.PubKey, error) {
	return r.pub, nil
}

// ResolveKEMKey holds no KEM keys.
func (fixedResolver) ResolveKEMKey(peer.ID) (crypto.KemPubKey, error) {
	return nil, peer.ErrNoKemKey
}
