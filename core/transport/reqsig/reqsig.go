// Package reqsig verifies requests signed in the Spacewave request signing
// form: a signature by the peer's key over the method, path, time, body hash
// and signed headers. Every server that accepts signed requests verifies them
// here, so one change to the form reaches them all.
//
// This package owns the peer key headers. X-Peer-ID names the signer. A legacy
// Ed25519 peer ID embeds its key. A raw ML-DSA-65 peer ID is the SHA-256 of
// the marshaled key carried in X-Peer-PubKey. A post-quantum PeerKeyBundle
// peer ID is the SHA-256 of the bundle's canonical bytes, and the
// self-signed bundle travels in X-Peer-Key-Bundle.
package reqsig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// ClockSkew bounds how far a signed request's timestamp may be from the
// server's clock.
const ClockSkew = 5 * time.Minute

// ErrInvalidSignature reports a request whose signature does not cover it.
var ErrInvalidSignature = errors.New("invalid request signature")

// ErrTimeOutOfRange reports a request signed more than ClockSkew from the
// server's clock, as a device whose clock is set wrong signs.
var ErrTimeOutOfRange = errors.New("request time is out of range")

// Verify returns the peer whose key signed r with body at a time near now,
// for the signing environment env. Supports both legacy inline Ed25519 peer IDs
// and hash-based PQ peer IDs carrying X-Peer-PubKey.
func Verify(r *http.Request, body []byte, env string, now time.Time) (peer.ID, error) {
	return VerifyWithResolver(r, body, env, now, nil)
}

// VerifyWithResolver verifies a signed request, resolving hash-based peer IDs
// from X-Peer-PubKey (verified against X-Peer-ID) or resolver, with fallback
// to legacy inline IDENTITY peer IDs.
func VerifyWithResolver(r *http.Request, body []byte, env string, now time.Time, resolver peer.KeyResolver) (peer.ID, error) {
	// Read the claimed peer and resolve its public key.
	pid, err := peer.IDB58Decode(r.Header.Get("X-Peer-ID"))
	if err != nil {
		return "", err
	}
	pub, err := ResolveRequestPubKey(r.Header, pid, resolver)
	if err != nil {
		return "", err
	}

	// Check timestamp, body hash, and signature under the resolved key.
	payload, signature, err := prepareVerifyPayload(r, body, env, now)
	if err != nil {
		return "", err
	}
	if ok, err := pub.Verify(payload, signature); err != nil || !ok {
		return "", ErrInvalidSignature
	}
	return pid, nil
}

// prepareVerifyPayload checks the timestamp, body hash, signed headers, and
// signature encoding of r and returns the marshaled SigningPayload and raw
// signature bytes without running public-key cryptography.
func prepareVerifyPayload(r *http.Request, body []byte, env string, now time.Time) ([]byte, []byte, error) {
	// Check signing time against ClockSkew.
	timestamp, err := strconv.ParseInt(r.Header.Get("X-Timestamp"), 10, 64)
	if err != nil {
		return nil, nil, err
	}
	if skew := now.Sub(time.UnixMilli(timestamp)); skew > ClockSkew || skew < -ClockSkew {
		return nil, nil, ErrTimeOutOfRange
	}

	// Hash the body into a stack buffer and compare any claimed hash first.
	digest := sha256.Sum256(body)
	var hexBuf [sha256.Size * 2]byte
	hex.Encode(hexBuf[:], digest[:])
	if claimed := r.Header.Get("X-Sw-Hash"); claimed != "" && claimed != string(hexBuf[:]) {
		return nil, nil, errors.New("request body hash mismatch")
	}
	bodyHash := string(hexBuf[:])

	// Rebuild the signed headers in the sorted order the signer used.
	headers, err := signedHeaders(r)
	if err != nil {
		return nil, nil, err
	}

	// Bind the signature to this request's method, path, body, and headers.
	payload, err := (&api.SigningPayload{
		EnvPrefix:     env,
		Method:        r.Method,
		Path:          r.URL.Path,
		TimestampMs:   timestamp,
		ContentLength: int64(len(body)),
		BodyHashHex:   bodyHash,
		SignedHeaders: headers,
	}).MarshalVT()
	if err != nil {
		return nil, nil, err
	}

	// Decode the base64 signature bytes.
	signature, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Signature"))
	if err != nil {
		return nil, nil, err
	}
	return payload, signature, nil
}

// Header names of the signer's key material.
const (
	// HeaderPeerKeyBundle carries the base64 self-signed PeerKeyBundle.
	HeaderPeerKeyBundle = "X-Peer-Key-Bundle"
	// HeaderPeerPubKey carries the base64 marshaled signing public key.
	HeaderPeerPubKey = "X-Peer-PubKey"
)

// ResolveRequestPubKey returns the key that must verify a request signed by
// pid, read from the X-Peer-Key-Bundle and X-Peer-PubKey headers of h, then
// from resolver, then from a legacy inline IDENTITY peer ID.
//
// Invariant: the returned key K belongs to pid. Either pid is the IDENTITY
// multihash of K, pid is the SHA-256 of K's marshaled bytes, or a
// self-signed bundle whose canonical bytes hash to pid names K as its
// signing key. A key header that disagrees with pid or with the bundle
// returns ErrInvalidSignature; it never falls back to another source.
func ResolveRequestPubKey(h http.Header, pid peer.ID, resolver peer.KeyResolver) (crypto.PubKey, error) {
	// Prefer a verified bundle when present (for PQ bundle peer IDs).
	if rawBundle := h.Get(HeaderPeerKeyBundle); rawBundle != "" {
		bundleBytes, err := base64.StdEncoding.DecodeString(rawBundle)
		if err != nil {
			return nil, errors.Wrap(err, "decode X-Peer-Key-Bundle")
		}
		bundle := &peer.PeerKeyBundle{}
		if err := bundle.UnmarshalVT(bundleBytes); err != nil {
			return nil, errors.Wrap(err, "unmarshal X-Peer-Key-Bundle")
		}
		bundlePub, err := bundleKeyFor(pid, bundle)
		if err != nil {
			return nil, err
		}
		if rawPub := h.Get(HeaderPeerPubKey); rawPub != "" {
			pub, err := decodePubKeyHeader(rawPub)
			if err != nil {
				return nil, err
			}
			if !pub.Equals(bundlePub) {
				return nil, ErrInvalidSignature
			}
		}
		return bundlePub, nil
	}

	// Prefer an explicit public key verified against pid (required for raw ML-DSA-65).
	if rawPub := h.Get(HeaderPeerPubKey); rawPub != "" {
		pub, err := decodePubKeyHeader(rawPub)
		if err != nil {
			return nil, err
		}
		if !pid.MatchesPublicKey(pub) {
			return nil, ErrInvalidSignature
		}
		return pub, nil
	}

	// Fall back to resolver (if supplied) or legacy inline IDENTITY peer IDs.
	return peer.ResolveSigningKey(resolver, pid)
}

// decodePubKeyHeader decodes the base64 marshaled key of X-Peer-PubKey.
func decodePubKeyHeader(raw string) (crypto.PubKey, error) {
	// Decode the base64 header, then the marshaled key.
	pubBytes, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.Wrap(err, "decode X-Peer-PubKey")
	}
	pub, err := crypto.UnmarshalPublicKey(pubBytes)
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal X-Peer-PubKey")
	}
	return pub, nil
}

// SetPeerKeyHeaders sets the key headers a verifier needs to resolve priv's
// public key without any server state: X-Peer-Key-Bundle when priv carries a
// PeerKeyBundle, which holds the signing key, otherwise X-Peer-PubKey for any
// key other than Ed25519, whose peer ID embeds it. A bundle and its
// signature come to about 13 KB of headers, so a client that can upload its
// bundle uses SetCompactPeerKeyHeaders instead.
func SetPeerKeyHeaders(h http.Header, priv crypto.PrivKey) error {
	// Carry the PQ PeerKeyBundle when present.
	if bundle := keyBundleOf(priv); bundle != nil {
		bundleBytes, err := bundle.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal peer key bundle")
		}
		h.Set(HeaderPeerKeyBundle, base64.StdEncoding.EncodeToString(bundleBytes))
		return nil
	}
	return setPubKeyHeader(h, priv)
}

// SetCompactPeerKeyHeaders sets the key headers of a client that uploads its
// PeerKeyBundle to PeerKeyBundlePath on peer_key_required: none for a bundle
// key or an Ed25519 key, and X-Peer-PubKey for a raw key of another type.
func SetCompactPeerKeyHeaders(h http.Header, priv crypto.PrivKey) error {
	if keyBundleOf(priv) != nil {
		return nil
	}
	return setPubKeyHeader(h, priv)
}

// KeyBundle returns the PeerKeyBundle priv carries, or nil.
func KeyBundle(priv crypto.PrivKey) *peer.PeerKeyBundle {
	return keyBundleOf(priv)
}

// PeerKeyBundleUpload returns the PeerKeyBundlePath request body for priv, or
// nil when priv carries no bundle.
func PeerKeyBundleUpload(priv crypto.PrivKey) *api.PutPeerKeyBundleRequest {
	bundle := keyBundleOf(priv)
	if bundle == nil {
		return nil
	}
	return &api.PutPeerKeyBundleRequest{KeyBundle: bundle}
}

// keyBundleOf returns the PeerKeyBundle priv carries, or nil.
func keyBundleOf(priv crypto.PrivKey) *peer.PeerKeyBundle {
	// Take the bundle of a bundle key, treating an empty one as absent.
	bpk, ok := priv.(peer.BundlePrivKey)
	if !ok {
		return nil
	}
	bundle := bpk.GetKeyBundle()
	if bundle.SizeVT() == 0 {
		return nil
	}
	return bundle
}

// setPubKeyHeader sets X-Peer-PubKey for a key other than Ed25519.
func setPubKeyHeader(h http.Header, priv crypto.PrivKey) error {
	// Skip an Ed25519 key, whose peer ID embeds it, and carry any other.
	if priv.Type() == crypto.KeyType_Ed25519 {
		return nil
	}
	pubBytes, err := crypto.MarshalPublicKey(priv.GetPublic())
	if err != nil {
		return errors.Wrap(err, "marshal public key")
	}
	h.Set(HeaderPeerPubKey, base64.StdEncoding.EncodeToString(pubBytes))
	return nil
}

// signedHeaders returns the "k=v,k=v" form of the headers selected by
// X-Signed-Headers. The header names must be sorted and distinct.
func signedHeaders(r *http.Request) (string, error) {
	// Read the named list. An empty list signs no header.
	list := r.Header.Get("X-Signed-Headers")
	if list == "" {
		return "", nil
	}

	// Scan the comma-separated names in one pass, verifying strict ascending
	// order without allocating intermediate slices.
	var out strings.Builder
	out.Grow(len(list) * 4)
	var prev string
	hasPrev := false
	for rem := list; ; {
		k := rem
		idx := strings.IndexByte(rem, ',')
		if idx >= 0 {
			k = rem[:idx]
		}
		if hasPrev {
			if prev >= k {
				return "", errors.New("signed headers are not sorted and distinct")
			}
			out.WriteByte(',')
		}
		prev = k
		hasPrev = true
		out.WriteString(k)
		out.WriteByte('=')
		out.WriteString(r.Header.Get(k))
		if idx < 0 {
			break
		}
		rem = rem[idx+1:]
	}
	return out.String(), nil
}
