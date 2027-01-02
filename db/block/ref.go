package block

import (
	"bytes"

	jsoniter "github.com/aperturerobotics/json-iterator-lite"
	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/aperturerobotics/protobuf-go-lite/json"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/hash"
)

const (
	// DefaultHashType is the hash type for new refs when callers do not choose
	// one.
	//
	// SHA256 matches hash.RecommendedHashType: SubtleCrypto in browsers supports
	// only the SHA family, and the goscript build sums only SHA-256 and SHA-1.
	// Peers must compute identical refs for identical content, so every build
	// target must agree on this default hash type for content addressing to
	// converge. A ref embeds its hash type in hash.Hash, so blocks written under a
	// previous default remain readable if the default hash type changes. The same
	// content would then hash to a new ref, and old and new writers would no
	// longer deduplicate or find each other's blocks.
	DefaultHashType = hash.HashType_HashType_SHA256
)

// NewBlockRef constructs a new block reference.
func NewBlockRef(hash *hash.Hash) *BlockRef {
	return &BlockRef{Hash: hash}
}

// NewBlockRefBlock constructs a new block reference block.
func NewBlockRefBlock() Block {
	return &BlockRef{}
}

// BuildBlockRef builds a block ref from put opts by hashing the data.
// If putOpts are nil, uses the default hash type.
func BuildBlockRef(data []byte, putOpts *PutOpts) (*BlockRef, error) {
	hashType := putOpts.SelectHashType(0)
	h, err := hashType.Sum(data)
	if err != nil {
		return nil, err
	}
	return &BlockRef{Hash: hash.NewHash(hashType, h)}, nil
}

// UnmarshalBlockRefB58 unmarshals a b58 string block ref.
func UnmarshalBlockRefB58(ref string) (*BlockRef, error) {
	// Treat an empty encoded reference as an absent block.
	if ref == "" {
		return nil, nil
	}

	// Decode the base58 bytes into a block reference.
	dat, err := b58.Decode(ref)
	if err != nil {
		return nil, err
	}
	r := &BlockRef{}
	if err := r.UnmarshalVT(dat); err != nil {
		return nil, err
	}

	// if a block ref string has non-zero length, it must not be empty.
	if err := r.Validate(false); err != nil {
		return nil, err
	}
	return r, nil
}

// UnmarshalBlockRefJSON tries to unmarshal an BlockRef from JSON.
func UnmarshalBlockRefJSON(data []byte) (*BlockRef, error) {
	ref := &BlockRef{}
	if err := ref.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return ref, nil
}

// Clone clones the block ref.
func (b *BlockRef) Clone() *BlockRef {
	if b == nil {
		return nil
	}
	return &BlockRef{
		Hash:        b.GetHash().Clone(),
		TransformId: b.GetTransformId(),
	}
}

// CloneBlockRefs returns a deep copy of refs, preserving nil entries.
// Returns nil for empty input.
func CloneBlockRefs(refs []*BlockRef) []*BlockRef {
	// Return nil for an empty reference slice.
	if len(refs) == 0 {
		return nil
	}

	// Size one RefArena when multiple non-empty references can share it.
	var arenaRefs, digestBytes int
	for _, ref := range refs {
		if digest := ref.GetHash().GetHash(); len(digest) > 0 {
			arenaRefs++
			digestBytes += len(digest)
		}
	}

	// Copy standard references out of the arena and fall back for edge cases.
	cloned := make([]*BlockRef, len(refs))
	var arena RefArena
	if arenaRefs > 1 {
		arena = NewRefArena(arenaRefs, digestBytes)
	}
	for i, ref := range refs {
		if ref == nil {
			continue
		}
		if digest := ref.GetHash().GetHash(); arenaRefs > 1 && len(digest) > 0 {
			out := arena.Ref(ref.GetHash().GetHashType(), digest)
			out.TransformId = ref.TransformId
			cloned[i] = out
			continue
		}
		cloned[i] = ref.Clone()
	}
	return cloned
}

// Validate validates the block ref.
func (b *BlockRef) Validate(allowEmpty bool) error {
	if !allowEmpty && b.GetEmpty() {
		return ErrEmptyBlockRef
	}
	if err := b.GetHash().Validate(); err != nil {
		return err
	}
	return nil
}

// VerifyData checks the given data matches the block ref.
// If errDetails is set, wraps the error with the unexpected and expected refs if mismatch.
func (b *BlockRef) VerifyData(data []byte, errDetails bool) error {
	if b.GetEmpty() {
		return ErrEmptyBlockRef
	}

	actualHash, err := b.GetHash().VerifyData(data)
	if err != nil {
		actualRef := b.Clone()
		if actualRef.Hash == nil {
			actualRef.Hash = &hash.Hash{}
		}
		actualRef.Hash.Hash = actualHash
		if errDetails {
			return errors.Wrapf(err, "expected block %s but got %s", b.MarshalLog(), actualRef.MarshalLog())
		}
		return err
	}

	return nil
}

// GetEmpty returns if the ref is empty.
func (b *BlockRef) GetEmpty() bool {
	return len(b.GetHash().GetHash()) == 0 || b.GetHash().GetHashType() == 0
}

// IsGitObjectID reports whether the ref has the form of a Git object ID, a
// SHA-1 hash. Spacewave stores no block under SHA-1 unless a caller asks for
// it, but a scan before the scanner dropped SHA-1 recorded Git object IDs in the
// child lists of blocks. The form alone does not show that no block is stored.
func (b *BlockRef) IsGitObjectID() bool {
	return b.GetHash().GetHashType() == hash.HashType_HashType_SHA1
}

// EqualsRef checks if two refs name the same block. A ref's identity is its
// hash, so two refs that differ only in their transform id are equal.
func (b *BlockRef) EqualsRef(oref *BlockRef) bool {
	// Two missing refs are equal, and a missing ref equals no other.
	if b == oref {
		return true
	}
	if b == nil || oref == nil {
		return false
	}

	// Compare the identities, so an unmarked ref compares as it always did.
	bid, oid := b.identity(), oref.identity()
	return bid.EqualVT(&oid)
}

// MarshalKey marshals the block ref for use as a key.
// The format should be reproducible and identical between versions.
// The key holds the ref's identity alone: a ref marked with a transform id
// has the key of the unmarked ref to the same block.
func (b *BlockRef) MarshalKey() ([]byte, error) {
	if b == nil {
		return nil, nil
	}
	id := b.identity()
	return id.MarshalVT()
}

// identity returns the ref without its transform id: the fields that name
// the block. It shares the ref's hash and copies nothing else.
func (b *BlockRef) identity() BlockRef {
	return BlockRef{Hash: b.Hash, unknownFields: b.unknownFields}
}

// mapKeyStackBytes bounds the marshaled reference MapKey builds on the stack:
// a hash and its type fit with room to spare.
const mapKeyStackBytes = 128

// RefKey is a comparable in-memory map key for a BlockRef's identity.
// Standard 32-byte hashes populate hashType and digest without allocating;
// non-standard hashes or unknown fields fall back to extra.
type RefKey struct {
	hasDigest bool
	hashType  int32
	digest    [32]byte
	extra     string
}

// Key returns the comparable in-memory map key for b's identity, allocating
// nothing for standard 32-byte hashes.
func (b *BlockRef) Key() RefKey {
	// A nil reference maps to the zero key.
	if b == nil {
		return RefKey{}
	}

	// Pack standard 32-byte hashes directly into the value struct when neither
	// the reference nor the nested Hash carries unknown protobuf fields.
	if len(b.unknownFields) == 0 {
		h := b.GetHash()
		digest := h.GetHash()
		if len(digest) == 32 && h.SizeVT() == protobuf_go_lite.SizeVarintNonZero(1, h.GetHashType())+protobuf_go_lite.SizeBytesNonEmpty(1, digest) {
			var k RefKey
			k.hasDigest = true
			k.hashType = int32(h.GetHashType())
			copy(k.digest[:], digest)
			return k
		}
	}
	return RefKey{extra: b.MapKey()}
}

// MapKey returns the marshaled reference as a string, for keying an in-memory
// map. It costs one allocation and skips the base58 encoding MarshalString pays
// for a printable form, so it suits a walk that keys every block it meets.
func (b *BlockRef) MapKey() string {
	// A nil or empty reference marshals to no bytes.
	if b == nil {
		return ""
	}
	id := b.identity()
	n := id.SizeVT()
	if n == 0 {
		return ""
	}

	// Marshal into a stack buffer when the reference fits, so the string's
	// copy is the one allocation.
	var stack [mapKeyStackBytes]byte
	var buf []byte
	if n <= len(stack) {
		buf = stack[:n]
	} else {
		buf = make([]byte, n)
	}
	_, _ = id.MarshalToSizedBufferVT(buf)
	return string(buf)
}

// MarshalString marshals the reference's identity to a string form, as
// MarshalKey does: a transform id is not part of it. MarshalWireString keeps
// the id.
func (b *BlockRef) MarshalString() string {
	if b == nil {
		return ""
	}
	dat, err := b.MarshalKey()
	if err != nil {
		// MarshalString ignores err here.
		// MarshalVT will not return an error for BlockRef.
		return ""
	}
	return b58.Encode(dat)
}

// MarshalWireString marshals the whole reference, with its transform id, to
// the string form ParseFromB58 and UnmarshalBlockRefB58 read. It is the form
// for a ref that is stored or sent and followed later, and equals
// MarshalString for a ref without a transform id.
func (b *BlockRef) MarshalWireString() string {
	// A missing reference has no string form.
	if b == nil {
		return ""
	}

	// Encode every field of the reference.
	dat, err := b.MarshalVT()
	if err != nil {
		// MarshalVT will not return an error for BlockRef.
		return ""
	}
	return b58.Encode(dat)
}

// MarshalLog marshals the reference for logging.
// If nil or empty returns <nil>.
func (b *BlockRef) MarshalLog() string {
	ref := b.MarshalString()
	if ref == "" {
		ref = "<nil>"
	}
	return ref
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (b *BlockRef) ApplyBlockRef(id uint32, ptr *BlockRef) error {
	switch id {
	case 1:
		if h := ptr.GetHash(); h.SizeVT() != 0 {
			b.Hash = h.Clone()
		} else {
			b.Hash = nil
		}
		b.TransformId = ptr.GetTransformId()
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
// May return nil, and values may also be nil.
// Note: GetBlockRefs does not include pending references (in a cursor).
func (b *BlockRef) GetBlockRefs() (map[uint32]*BlockRef, error) {
	return nil, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (b *BlockRef) GetBlockRefCtor(id uint32) Ctor {
	return nil
}

// LessThan checks if the ref is less than another.
// 1. Empty is sorted to the end.
// 2. Hash type is sorted.
// 3. Hash itself is sorted in bytes ordering.
func (b *BlockRef) LessThan(other *BlockRef) bool {
	// Order empty block references after populated references.
	if b.GetEmpty() {
		return false
	}
	if other.GetEmpty() {
		return true
	}

	// Compare block hash types before comparing their hash bytes.
	bh := b.GetHash()
	oh := other.GetHash()
	bht := bh.GetHashType()
	oht := oh.GetHashType()
	if bht != oht {
		return bht < oht
	}
	return bytes.Compare(bh.GetHash(), oh.GetHash()) < 0
}

// ParseFromB58 parses the object ref from a base58 string.
func (b *BlockRef) ParseFromB58(ref string) error {
	dat, err := b58.Decode(ref)
	if err != nil {
		return err
	}
	return b.UnmarshalVT(dat)
}

// MarshalProtoJSON marshals the BlockRef message to JSON.
func (b *BlockRef) MarshalProtoJSON(s *json.MarshalState) {
	if b == nil || b.SizeVT() == 0 {
		s.WriteNil()
		return
	}
	s.WriteString(b.MarshalWireString())
}

// MarshalJSON marshals the BlockRef to JSON.
func (b *BlockRef) MarshalJSON() ([]byte, error) {
	return json.DefaultMarshalerConfig.Marshal(b)
}

// UnmarshalProtoJSON unmarshals the BlockRef message from JSON.
func (b *BlockRef) UnmarshalProtoJSON(s *json.UnmarshalState) {
	if s.ReadNil() {
		return
	}
	if s.WhatIsNext() == jsoniter.StringValue {
		if err := b.ParseFromB58(s.ReadString()); err != nil {
			s.SetError(err)
		}
		return
	}
	s.ReadObject(func(key string) {
		switch key {
		default:
			s.Skip() // ignore unknown field
		case "hash":
			if s.ReadNil() {
				b.Hash = nil
				return
			}
			b.Hash = &hash.Hash{}
			b.Hash.UnmarshalProtoJSON(s.WithField("hash", true))
		case "transformId", "transform_id":
			b.TransformId = s.ReadUint32()
		}
	})
}

// UnmarshalJSON unmarshals the BlockRef from JSON.
func (b *BlockRef) UnmarshalJSON(dat []byte) error {
	return json.DefaultUnmarshalerConfig.Unmarshal(dat, b)
}

// _ is a type assertion
var (
	_ Block         = (*BlockRef)(nil)
	_ BlockWithRefs = (*BlockRef)(nil)

	_ json.Marshaler   = (*BlockRef)(nil)
	_ json.Unmarshaler = (*BlockRef)(nil)
)
