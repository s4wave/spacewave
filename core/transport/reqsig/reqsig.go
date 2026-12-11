// Package reqsig verifies requests signed in the Spacewave request signing
// form: an Ed25519 signature by the peer's key over the method, path, time,
// body hash and signed headers. Every server that accepts signed requests
// verifies them here, so one change to the form reaches them all.
package reqsig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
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
	// Read the claimed peer, resolve its public key, and check signing time.
	pid, err := peer.IDB58Decode(r.Header.Get("X-Peer-ID"))
	if err != nil {
		return "", err
	}
	pub, err := resolveRequestPubKey(r, pid, resolver)
	if err != nil {
		return "", err
	}
	timestamp, err := strconv.ParseInt(r.Header.Get("X-Timestamp"), 10, 64)
	if err != nil {
		return "", err
	}
	if skew := now.Sub(time.UnixMilli(timestamp)); skew > ClockSkew || skew < -ClockSkew {
		return "", ErrTimeOutOfRange
	}

	// Hash the body, and compare any claimed hash with the body hash.
	digest := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(digest[:])
	if claimed := r.Header.Get("X-Sw-Hash"); claimed != "" && claimed != bodyHash {
		return "", errors.New("request body hash mismatch")
	}

	// Rebuild the signed headers in the sorted order the signer used.
	headers, err := signedHeaders(r)
	if err != nil {
		return "", err
	}

	// Bind the signature to this request's method, path, body and headers.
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
		return "", err
	}

	// Check the signature over that payload.
	signature, err := base64.StdEncoding.DecodeString(r.Header.Get("X-Signature"))
	if err != nil {
		return "", err
	}
	if ok, err := pub.Verify(payload, signature); err != nil || !ok {
		return "", ErrInvalidSignature
	}
	return pid, nil
}

// resolveRequestPubKey resolves the signing key for pid from X-Peer-Key-Bundle,
// X-Peer-PubKey, resolver, or legacy inline IDENTITY multihashes.
func resolveRequestPubKey(r *http.Request, pid peer.ID, resolver peer.KeyResolver) (crypto.PubKey, error) {
	// Prefer a verified X-Peer-Key-Bundle header when present (for PQ bundle peer IDs).
	if rawBundle := r.Header.Get("X-Peer-Key-Bundle"); rawBundle != "" {
		bundleBytes, err := base64.StdEncoding.DecodeString(rawBundle)
		if err != nil {
			return nil, errors.Wrap(err, "decode X-Peer-Key-Bundle")
		}
		bundle := &peer.PeerKeyBundle{}
		if err := bundle.UnmarshalVT(bundleBytes); err != nil {
			return nil, errors.Wrap(err, "unmarshal X-Peer-Key-Bundle")
		}
		bundlePub, _, err := bundle.Verify()
		if err != nil {
			return nil, errors.Wrap(err, "verify X-Peer-Key-Bundle")
		}
		if !pid.MatchesBundle(bundle) {
			return nil, ErrInvalidSignature
		}
		if rawPub := r.Header.Get("X-Peer-PubKey"); rawPub != "" {
			pubBytes, err := base64.StdEncoding.DecodeString(rawPub)
			if err != nil {
				return nil, errors.Wrap(err, "decode X-Peer-PubKey")
			}
			pub, err := crypto.UnmarshalPublicKey(pubBytes)
			if err != nil {
				return nil, errors.Wrap(err, "unmarshal X-Peer-PubKey")
			}
			if !pub.Equals(bundlePub) {
				return nil, ErrInvalidSignature
			}
		}
		return bundlePub, nil
	}

	// Prefer an explicit X-Peer-PubKey header verified against pid (required for raw ML-DSA-65).
	if rawPub := r.Header.Get("X-Peer-PubKey"); rawPub != "" {
		pubBytes, err := base64.StdEncoding.DecodeString(rawPub)
		if err != nil {
			return nil, errors.Wrap(err, "decode X-Peer-PubKey")
		}
		pub, err := crypto.UnmarshalPublicKey(pubBytes)
		if err != nil {
			return nil, errors.Wrap(err, "unmarshal X-Peer-PubKey")
		}
		if !pid.MatchesPublicKey(pub) {
			return nil, ErrInvalidSignature
		}
		return pub, nil
	}

	// Fall back to resolver (if supplied) or legacy inline IDENTITY peer IDs.
	return peer.ResolveSigningKey(resolver, pid)
}

// signedHeaders returns the "k=v,k=v" form of the headers selected by
// X-Signed-Headers. The header names must be sorted and distinct.
func signedHeaders(r *http.Request) (string, error) {
	// Read the named list. An empty list signs no header.
	list := r.Header.Get("X-Signed-Headers")
	if list == "" {
		return "", nil
	}
	keys := strings.Split(list, ",")
	if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
		return "", errors.New("signed headers are not sorted and distinct")
	}
	var out strings.Builder
	for i, k := range keys {
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteString(k)
		out.WriteByte('=')
		out.WriteString(r.Header.Get(k))
	}
	return out.String(), nil
}
