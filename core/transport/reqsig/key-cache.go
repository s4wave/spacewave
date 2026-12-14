package reqsig

import (
	"container/list"
	"net/http"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// PeerKeyBundlePath is the route a signer uploads its PeerKeyBundle to with a
// PutPeerKeyBundleRequest body.
const PeerKeyBundlePath = "/api/peer/key-bundle"

// CodePeerKeyRequired is the error code of the 401 response to a request
// signed by a post-quantum peer whose key the server does not hold. The
// client uploads its bundle to PeerKeyBundlePath and retries once.
const CodePeerKeyRequired = "peer_key_required"

// ErrPeerKeyRequired reports a request from a peer ID that embeds no key,
// carrying no key headers, whose key the KeyCache does not hold.
var ErrPeerKeyRequired = errors.New("peer key required")

// DefaultKeyCacheEntries bounds a KeyCache by default. An ML-DSA-65 key
// marshals to about 1.95 KB, so a full cache holds about 8 MB.
const DefaultKeyCacheEntries = 4096

// KeyCache holds the signing keys of post-quantum peers whose requests
// verified, so later requests name the signer by peer ID alone. It is a
// bounded LRU in memory: an eviction or a restart costs the peer one upload.
// It stores marshaled keys and parses one per lookup, because a parsed
// ML-DSA-65 key is many times larger.
//
// Invariant: every entry maps a peer ID to the key that peer ID commits to.
// Entries enter only through Admit, which takes a RequestKey built by this
// package from a key header or bundle checked against the peer ID.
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
		return &RequestKey{pid: pid, pub: pub, cacheable: !embedsKey(pid)}, nil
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

// Admit caches key after the request it came with verified under it. A key
// a peer ID embeds, or one already read from the cache, is not cached.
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
