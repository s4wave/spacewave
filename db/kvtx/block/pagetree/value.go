package kvtx_block_pagetree

import (
	"encoding/binary"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// valueKind is how a page entry stores its value: the low bits of its tag.
type valueKind uint8

const (
	// kindInline is a value whose bytes are the payload.
	kindInline valueKind = iota
	// kindBlob is a value held by the blob.Blob the payload references.
	kindBlob
	// kindBlock is a value block the payload references, which the caller
	// stored with SetCursorAtKey. An empty payload is the empty reference.
	kindBlock
	// kindSpilled is an inline value a full leaf moved to a raw blob.Blob.
	// The payload is the value's length followed by the Blob's reference.
	kindSpilled
	// kindChild is the reference of a child page, in an internal page.
	kindChild
)

// kindBits is the number of tag bits that hold the kind.
const kindBits = 3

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
// and its digest. An empty reference appends nothing.
func appendRef(dst []byte, ref *block.BlockRef) []byte {
	h := ref.GetHash()
	if len(h.GetHash()) == 0 {
		return dst
	}
	return append(binary.AppendUvarint(dst, uint64(h.GetHashType())), h.GetHash()...) //nolint:gosec // a hash type is a nonnegative enum
}

// parseRef returns the hash type and digest an encoded reference holds. The
// digest aliases data. An encoding with no digest is malformed.
func parseRef(data []byte) (hash.HashType, []byte, bool) {
	hashType, n := binary.Uvarint(data)
	if n <= 0 || n != uvarintLen(hashType) || hashType == 0 || hashType > 1<<31-1 || n == len(data) {
		return 0, nil, false
	}
	return hash.HashType(hashType), data[n:], true
}

// decodeRef returns the reference encoded in data as a BlockRef that owns its
// digest, or nil for the empty reference.
func decodeRef(data []byte) *block.BlockRef {
	hashType, digest, ok := parseRef(data)
	if !ok {
		return nil
	}
	return &block.BlockRef{Hash: hash.NewHash(hashType, append([]byte(nil), digest...))}
}

// appendSpilled appends the payload of a spilled value to dst: the value's
// length and the reference of the Blob that holds it.
func appendSpilled(dst []byte, valueLen int, ref *block.BlockRef) []byte {
	return appendRef(binary.AppendUvarint(dst, uint64(valueLen)), ref) //nolint:gosec // a length is not negative
}

// parseSpilled returns the value length and the encoded reference a spilled
// payload holds. A spilled value is longer than spillFloor and within
// InlineValueLimit, since no other value spills.
func parseSpilled(payload []byte) (int, []byte, bool) {
	valueLen, n := binary.Uvarint(payload)
	if n <= 0 || n != uvarintLen(valueLen) || valueLen <= spillFloor || valueLen > InlineValueLimit {
		return 0, nil, false
	}
	return int(valueLen), payload[n:], true
}

// entryRef returns the encoded reference an entry of the given kind holds in
// its payload, or nil when the entry holds none.
func entryRef(kind valueKind, payload []byte) []byte {
	switch kind {
	case kindBlob, kindBlock, kindChild:
		return payload
	case kindSpilled:
		_, ref, _ := parseSpilled(payload)
		return ref
	default:
		return nil
	}
}
