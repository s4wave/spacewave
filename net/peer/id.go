package peer

import (
	"crypto/sha256"
	"encoding/binary"

	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
)

const (
	// mhIdentity is the multihash IDENTITY function code.
	mhIdentity uint64 = 0x00
	// mhSHA256 is the multihash SHA2-256 function code.
	mhSHA256 uint64 = 0x12
	// maxInlineKeyBytes is the maximum marshaled public key length inlined in
	// an IDENTITY multihash (matching libp2p: Ed25519 is 36 bytes; larger keys
	// such as ML-DSA-65 use SHA-256 multihashes).
	maxInlineKeyBytes = 42
	// maxIDB58Len is the longest base58 peer ID that is decoded. The longest ID
	// that IDFromPublicKey returns encodes to 61 characters.
	maxIDB58Len = 128
)

// ID is a peer identifier derived from a public key's multihash.
//
// The raw bytes are a multihash: varint(hash_code) + varint(digest_len) + digest.
// The IDENTITY multihash is always used, embedding the full marshaled public key.
//
// The string representation is base58-encoded.
type ID string

// String returns the base58-encoded peer ID.
func (id ID) String() string {
	return b58.Encode([]byte(id))
}

// ShortString returns a short representation of the peer ID.
func (id ID) ShortString() string {
	// Compute the printable ID before deciding whether to abbreviate it.
	pid := id.String()
	if len(pid) <= 10 {
		return pid
	}
	return pid[:2] + "*" + pid[len(pid)-6:]
}

// Validate checks that the ID is a non-empty, well-formed multihash
// (either IDENTITY or 32-byte SHA-256).
func (id ID) Validate() error {
	if id == "" {
		return ErrEmptyPeerID
	}
	code, digest, err := decodeMultihash([]byte(id))
	if err != nil {
		return err
	}
	switch code {
	case mhIdentity:
		if len(digest) == 0 {
			return ErrNoPublicKey
		}
		return nil
	case mhSHA256:
		if len(digest) != sha256.Size {
			return errors.Errorf("sha256 multihash digest length = %d, want %d", len(digest), sha256.Size)
		}
		return nil
	default:
		return errors.Errorf("unsupported peer id multihash code 0x%x", code)
	}
}

// MatchesPublicKey tests whether this ID was derived from the public key pk.
func (id ID) MatchesPublicKey(pk crypto.PubKey) bool {
	// Derive the candidate ID from the public key.
	oid, err := IDFromPublicKey(pk)
	if err != nil {
		return false
	}
	return oid == id
}

// MatchesPrivateKey tests whether this ID was derived from the secret key sk.
func (id ID) MatchesPrivateKey(sk crypto.PrivKey) bool {
	if b, ok := sk.(BundlePrivKey); ok {
		if bundle := b.GetKeyBundle(); bundle != nil {
			return id.MatchesBundle(bundle)
		}
	}
	return id.MatchesPublicKey(sk.GetPublic())
}

// ExtractPublicKey extracts the public key from an ID.
//
// All peer IDs embed the full public key using the IDENTITY multihash.
func (id ID) ExtractPublicKey() (crypto.PubKey, error) {
	// Decode the multihash and recover its embedded public key bytes.
	code, digest, err := decodeMultihash([]byte(id))
	if err != nil {
		return nil, err
	}

	// Require the identity multihash form that carries a public key.
	if code != mhIdentity {
		return nil, ErrNoPublicKey
	}

	// Unmarshal the embedded public key.
	return crypto.UnmarshalPublicKey(digest)
}

// IDFromBytes casts a byte slice to the ID type and validates that
// the value is a well-formed multihash.
func IDFromBytes(b []byte) (ID, error) {
	// Validate the multihash before converting the bytes to an ID.
	if _, _, err := decodeMultihash(b); err != nil {
		return "", err
	}
	return ID(b), nil
}

// IDB58Decode returns a base58-decoded peer ID.
func IDB58Decode(s string) (ID, error) {
	// Refuse an oversized ID, since decoding takes time quadratic in its length.
	if len(s) > maxIDB58Len {
		return "", errors.Errorf("failed to parse peer ID: length %d exceeds %d", len(s), maxIDB58Len)
	}

	// Decode the base58 representation before validating its multihash.
	m, err := b58.Decode(s)
	if err != nil {
		return "", errors.Wrap(err, "failed to parse peer ID")
	}

	// Validate and convert the decoded multihash.
	return IDFromBytes(m)
}

// IDB58Encode returns the base58-encoded string of a peer ID.
func IDB58Encode(id ID) string {
	return b58.Encode([]byte(id))
}

// IDFromPublicKey returns the peer ID corresponding to pk.
//
// Keys up to maxInlineKeyBytes (Ed25519) use the IDENTITY multihash for
// compatibility with existing peer IDs; larger keys (such as ML-DSA-65) use
// a compact 32-byte SHA-256 multihash.
func IDFromPublicKey(pk crypto.PubKey) (ID, error) {
	// Marshal the public key and inline small keys; hash larger keys with SHA-256.
	b, err := crypto.MarshalPublicKey(pk)
	if err != nil {
		return "", err
	}
	if len(b) <= maxInlineKeyBytes {
		return ID(encodeMultihash(mhIdentity, b)), nil
	}
	sum := sha256.Sum256(b)
	return ID(encodeMultihash(mhSHA256, sum[:])), nil
}

// IDFromPrivateKey returns the peer ID corresponding to sk.
func IDFromPrivateKey(sk crypto.PrivKey) (ID, error) {
	if b, ok := sk.(BundlePrivKey); ok {
		if bundle := b.GetKeyBundle(); bundle != nil {
			return IDFromBundle(bundle)
		}
	}
	return IDFromPublicKey(sk.GetPublic())
}

// IDsToString converts a slice of IDs to strings.
func IDsToString(ids []ID) []string {
	// Convert each peer ID to its base58 representation.
	out := make([]string, len(ids))
	for i := range ids {
		out[i] = ids[i].String()
	}
	return out
}

// encodeMultihash encodes a multihash: varint(code) + varint(len(digest)) + digest.
func encodeMultihash(code uint64, digest []byte) []byte {
	// Encode the multihash header and digest into a contiguous byte buffer.
	buf := make([]byte, binary.MaxVarintLen64*2+len(digest))
	n := binary.PutUvarint(buf, code)
	n += binary.PutUvarint(buf[n:], uint64(len(digest)))
	n += copy(buf[n:], digest)
	return buf[:n]
}

// decodeMultihash decodes a multihash into its function code and digest.
func decodeMultihash(b []byte) (code uint64, digest []byte, err error) {
	// Reject an empty multihash.
	if len(b) == 0 {
		return 0, nil, errors.New("multihash too short")
	}

	// Decode the function code and advance past its varint.
	code, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, nil, errors.New("invalid multihash varint")
	}
	b = b[n:]

	// Decode the digest length and advance to the digest.
	dlen, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, nil, errors.New("invalid multihash digest length varint")
	}
	b = b[n:]

	// Verify that the encoded digest length matches the remaining bytes.
	if uint64(len(b)) != dlen {
		return 0, nil, errors.Errorf("multihash digest length mismatch: expected %d, got %d", dlen, len(b))
	}
	return code, b, nil
}
