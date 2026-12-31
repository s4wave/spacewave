// Package duetmail is the protocol between the duet-bridge service and the
// duet-mail client: the request signature, the message encoding and the error
// codes.
package duetmail

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// MaxClockSkew is how far a signed time may be from the server's clock.
	MaxClockSkew = time.Minute
	// signContext separates these signatures from others by the same key.
	signContext = "s4wave/spacewave 2026-12-31 duet mail bridge request v1"
	// nonceSize is the length of a request nonce in bytes.
	nonceSize = 16
)

// The headers that carry a signature. The signature covers no header, since a
// proxy may change them.
const (
	headerPeer      = "X-Duet-Peer"
	headerTime      = "X-Duet-Time"
	headerNonce     = "X-Duet-Nonce"
	headerSignature = "X-Duet-Signature"
)

// Auth is the signature a request carries.
type Auth struct {
	// Peer names the Ed25519 key that signed the request.
	Peer peer.ID
	// Time is when the request was signed, in whole seconds.
	Time time.Time
	// Nonce is the random value that makes the request unique, in hex.
	Nonce string
	// signature is the raw signature.
	signature []byte
}

// SignRequest signs r, whose body is body, for the bridge at audience. The
// audience is the bridge's public URL, so one bridge cannot pass a request on
// to another.
func SignRequest(r *http.Request, body []byte, audience string, key crypto.PrivKey, now time.Time) error {
	// Choose the nonce and name the signer.
	var raw [nonceSize]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return err
	}
	auth := Auth{Peer: id, Time: time.Unix(now.Unix(), 0), Nonce: hex.EncodeToString(raw[:])}

	// Sign the request and attach the signature.
	sig, err := peer.NewSignature(signContext, key, hash.HashType_HashType_SHA256, auth.payload(r, body, audience), false)
	if err != nil {
		return err
	}
	r.Header.Set(headerPeer, id.String())
	r.Header.Set(headerTime, strconv.FormatInt(auth.Time.Unix(), 10))
	r.Header.Set(headerNonce, auth.Nonce)
	r.Header.Set(headerSignature, base64.StdEncoding.EncodeToString(sig.GetSigData()))
	return nil
}

// ParseAuth reads the signature headers of r without checking the signature.
func ParseAuth(r *http.Request) (*Auth, error) {
	// Read the signer.
	id, err := peer.IDB58Decode(r.Header.Get(headerPeer))
	if err != nil {
		return nil, errors.New("missing or invalid " + headerPeer)
	}

	// Read the signing time and the nonce, in the one form the client writes.
	seconds, err := strconv.ParseInt(r.Header.Get(headerTime), 10, 64)
	if err != nil {
		return nil, errors.New("missing or invalid " + headerTime)
	}
	nonce := r.Header.Get(headerNonce)
	raw, err := hex.DecodeString(nonce)
	if err != nil || len(raw) != nonceSize || nonce != strings.ToLower(nonce) {
		return nil, errors.New("missing or invalid " + headerNonce)
	}

	// Read the signature.
	signature, err := base64.StdEncoding.DecodeString(r.Header.Get(headerSignature))
	if err != nil || len(signature) == 0 {
		return nil, errors.New("missing or invalid " + headerSignature)
	}
	return &Auth{Peer: id, Time: time.Unix(seconds, 0), Nonce: nonce, signature: signature}, nil
}

// InTime reports whether the request was signed within MaxClockSkew of now.
func (a *Auth) InTime(now time.Time) bool {
	return !a.Time.Before(now.Add(-MaxClockSkew)) && !a.Time.After(now.Add(MaxClockSkew))
}

// Verify checks that a.Peer signed r and body for audience.
func (a *Auth) Verify(r *http.Request, body []byte, audience string) error {
	// Take the key out of the peer ID, which embeds an Ed25519 key.
	pub, err := PublicKey(a.Peer)
	if err != nil {
		return err
	}

	// Check the signature over the request as this server received it.
	sig := &peer.Signature{HashType: hash.HashType_HashType_SHA256, SigData: a.signature}
	ok, err := sig.VerifyWithPublic(signContext, pub, a.payload(r, body, audience))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the signature does not cover this request")
	}
	return nil
}

// payload returns the signed text: one line for each covered part. No part can
// hold a newline, so no two requests share a text.
func (a *Auth) payload(r *http.Request, body []byte, audience string) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{
		audience,
		r.Method,
		r.URL.EscapedPath(),
		r.URL.RawQuery,
		hex.EncodeToString(sum[:]),
		strconv.FormatInt(a.Time.Unix(), 10),
		a.Nonce,
	}, "\n"))
}

// PublicKey returns the Ed25519 key that id embeds.
func PublicKey(id peer.ID) (crypto.PubKey, error) {
	// Refuse other key types, whose peer IDs may not hold the key.
	pub, err := id.ExtractPublicKey()
	if err != nil {
		return nil, err
	}
	if pub.Type() != crypto.KeyType_Ed25519 {
		return nil, errors.New("the key is not an Ed25519 key")
	}
	return pub, nil
}

// Fingerprint returns the first 128 bits of the SHA-256 of id's public key in
// groups of four hex digits, for a person to compare.
func Fingerprint(id peer.ID) (string, error) {
	// Hash the marshaled public key.
	pub, err := PublicKey(id)
	if err != nil {
		return "", err
	}
	data, err := crypto.MarshalPublicKey(pub)
	if err != nil {
		return "", err
	}

	// Write its first half as eight groups.
	sum := sha256.Sum256(data)
	digits := hex.EncodeToString(sum[:16])
	groups := make([]string, 0, len(digits)/4)
	for i := 0; i < len(digits); i += 4 {
		groups = append(groups, digits[i:i+4])
	}
	return strings.Join(groups, " "), nil
}

// ParseBaseURL checks a bridge or homeserver URL and returns it without a
// trailing slash. It requires https, except on a loopback address, because
// passwords and messages travel over it.
func ParseBaseURL(raw string) (*url.URL, error) {
	// Require an absolute URL that holds only an origin and a path.
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return nil, errors.New("the URL is not valid")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the URL must hold only a scheme, a host and a path")
	}

	// Require encryption off this machine.
	if u.Scheme != "https" && (u.Scheme != "http" || !IsLoopback(u.Hostname())) {
		return nil, errors.New("the URL must use https unless its host is a loopback address")
	}
	u.Host = strings.ToLower(u.Host)
	return u, nil
}
