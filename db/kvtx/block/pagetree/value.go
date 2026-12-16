package kvtx_block_pagetree

import (
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx/block/pagetree/wire"
	"github.com/s4wave/spacewave/net/hash"
)

// valueKind is how a page entry stores its value: the low bits of its tag.
type valueKind = wire.ValueKind

const (
	// kindInline is a value whose bytes are the payload.
	kindInline = wire.KindInline
	// kindBlob is a value held by the blob.Blob the payload references.
	kindBlob = wire.KindBlob
	// kindBlock is a value block the payload references, which the caller
	// stored with SetCursorAtKey. An empty payload is the empty reference.
	kindBlock = wire.KindBlock
	// kindSpilled is an inline value a full leaf moved to a raw blob.Blob.
	// The payload is the value's length followed by the Blob's reference.
	kindSpilled = wire.KindSpilled
	// kindChild is the reference of a child page, in an internal page.
	kindChild = wire.KindChild
)

// kindBits is the number of tag bits that hold the kind.
const kindBits = wire.KindBits

// entry is one key and its encoded value: the unit a page is built from.
type entry struct {
	// key is the entry's whole key.
	key []byte
	// kind is how payload stores the value.
	kind valueKind
	// payload is the value as its page encodes it.
	payload []byte
}

// valueSize returns the encoded size of the entry's tag and payload.
func (e *entry) valueSize() int {
	return valueSize(len(e.payload))
}

// inlineLen returns the length of the entry's value when it is a byte value
// its leaf may hold inline or spill, and false for any other value.
func (e *entry) inlineLen() (int, bool) {
	switch e.kind {
	case kindInline:
		return len(e.payload), true
	case kindSpilled:
		n, _, ok := parseSpilled(e.payload)
		return n, ok
	default:
		return 0, false
	}
}

// valueSize returns the encoded size of a tag and its payload of n bytes.
func valueSize(n int) int {
	return uvarintLen(uint64(n)<<kindBits) + n //nolint:gosec // a length is not negative
}

// appendRef appends the encoding of ref to dst: its hash type as a uvarint
// and its digest, after a marker and the transform id when ref carries one.
// An empty reference appends nothing.
func appendRef(dst []byte, ref *block.BlockRef) []byte {
	return wire.AppendRef(dst, ref)
}

// appendMarkedRef appends the encoding of the reference to the block that
// the encoded reference data names, marked with the transform id, or
// unmarked for id zero. data is a reference parseMarkedRef accepts.
func appendMarkedRef(dst, data []byte, id uint32) []byte {
	return wire.AppendMarkedRef(dst, data, id)
}

// parseMarkedRef returns the transform id, the hash type and the digest an
// encoded reference holds. The id is zero for a reference without a marker.
// The digest aliases data.
func parseMarkedRef(data []byte) (uint32, hash.HashType, []byte, bool) {
	return wire.ParseMarkedRef(data)
}

// parseRef returns the hash type and digest an encoded reference holds, which
// name its block whatever transform id the reference carries. The digest
// aliases data. An encoding with no digest is malformed.
func parseRef(data []byte) (hash.HashType, []byte, bool) {
	return wire.ParseRef(data)
}

// refIdentity returns the hash type and digest of the encoded reference data
// without its transform id: the bytes that name its block. It aliases data.
func refIdentity(data []byte) []byte {
	return wire.RefIdentity(data)
}

// refTransformID returns the transform id the encoded reference data
// carries, or zero.
func refTransformID(data []byte) uint32 {
	return wire.RefTransformID(data)
}

// decodeRef returns the reference encoded in data as a BlockRef that owns its
// digest, or nil for the empty reference.
func decodeRef(data []byte) *block.BlockRef {
	return wire.DecodeRef(data)
}

// appendSpilled appends the payload of a spilled value to dst: the value's
// length and the reference of the Blob that holds it.
func appendSpilled(dst []byte, valueLen int, ref *block.BlockRef) []byte {
	return wire.AppendSpilled(dst, valueLen, ref)
}

// parseSpilled returns the value length and the encoded reference a spilled
// payload holds. A spilled value is longer than spillFloor and within
// InlineValueLimit, since no other value spills.
func parseSpilled(payload []byte) (int, []byte, bool) {
	return wire.ParseSpilled(payload)
}

// entryRef returns the encoded reference an entry of the given kind holds in
// its payload, or nil when the entry holds none.
func entryRef(kind valueKind, payload []byte) []byte {
	return wire.EntryRef(kind, payload)
}
