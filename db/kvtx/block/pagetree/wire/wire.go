// Package wire decodes and validates the binary page format of pagetree
// without depending on blob or kvtx packages, so lower-layer reference tools
// such as db/block/refscan can inspect pages with one shared implementation.
package wire

import (
	"bytes"
	"encoding/binary"
	stderrors "errors"
	"math"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

const (
	// PageFormat is the first byte of every encoded page.
	PageFormat = 1
	// HeaderSize is the encoded size of a page's format and level.
	HeaderSize = 2
	// RestartInterval is the number of entries between two restart points.
	RestartInterval = 16
	// RestartSize is the encoded size of one restart offset.
	RestartSize = 4
	// FixedSize is the encoded size of a page's format, level and count.
	FixedSize = 6
	// MinEntrySize is the least encoded size of an entry: one byte each for
	// its shared length, suffix length and tag, and a key suffix of one byte.
	MinEntrySize = 4
	// KindBits is the number of tag bits that hold the value kind.
	KindBits = 3
	// MaxPageBytes is the greatest encoded size Decode accepts. It keeps every
	// offset, length and tag within 31 bits across all platforms.
	MaxPageBytes = math.MaxInt32>>KindBits - 1
	// InlineValueLimit is the longest byte value stored inline in a leaf.
	InlineValueLimit = 1024
	// SpillFloor is the longest inline value a full leaf never spills.
	SpillFloor = 46
)

// ErrMalformedPage is returned for a page whose bytes are not the one
// encoding of a list of entries.
var ErrMalformedPage = stderrors.New("pagetree: malformed page")

// ValueKind is how a page entry stores its value: the low bits of its tag.
type ValueKind uint8

const (
	// KindInline is a value whose bytes are the payload.
	KindInline ValueKind = iota
	// KindBlob is a value held by the blob.Blob the payload references.
	KindBlob
	// KindBlock is a value block the payload references, which the caller
	// stored with SetCursorAtKey. An empty payload is the empty reference.
	KindBlock
	// KindSpilled is an inline value a full leaf moved to a raw blob.Blob.
	// The payload is the value's length followed by the Blob's reference.
	KindSpilled
	// KindChild is the reference of a child page, in an internal page.
	KindChild
)

// Entry locates one entry in an encoded page's data buffer.
type Entry struct {
	// Suffix is the offset of the entry's key suffix.
	Suffix uint32
	// Shared is the number of key bytes shared with the previous entry.
	Shared uint32
	// Unshared is the length of the key suffix. The payload follows it.
	Unshared uint32
	// Tag is the payload's length and kind.
	Tag uint32
}

// Kind returns how entry e stores its value.
func (e Entry) Kind() ValueKind {
	return ValueKind(e.Tag & (1<<KindBits - 1))
}

// Payload returns the encoded value of entry e from data, aliasing data.
func (e Entry) Payload(data []byte) []byte {
	start := e.Suffix + e.Unshared
	end := start + e.Tag>>KindBits
	return data[start:end:end]
}

// UvarintLen returns the encoded size of v as a uvarint.
func UvarintLen(v uint64) int {
	var buf [binary.MaxVarintLen64]byte
	return binary.PutUvarint(buf[:], v)
}

// RefMarker is the first byte of an encoded reference that carries a
// transform id. No hash type is zero, so an unmarked reference never starts
// with it.
const RefMarker = 0

// AppendRef appends the encoding of ref to dst: its hash type as a uvarint
// and its digest, after a marker and the transform id when ref carries one.
// An empty reference appends nothing.
func AppendRef(dst []byte, ref *block.BlockRef) []byte {
	// An empty reference has no encoding.
	h := ref.GetHash()
	if len(h.GetHash()) == 0 {
		return dst
	}

	// Name the transform conf of a block that is not encoded as its page is.
	if id := ref.GetTransformId(); id != 0 {
		dst = binary.AppendUvarint(append(dst, RefMarker), uint64(id))
	}
	return append(binary.AppendUvarint(dst, uint64(h.GetHashType())), h.GetHash()...) //nolint:gosec // a hash type is a nonnegative enum
}

// AppendMarkedRef appends the encoding of the reference to the block that
// the encoded reference data names, marked with the transform id, or
// unmarked for id zero. data is a reference ParseMarkedRef accepts.
func AppendMarkedRef(dst, data []byte, id uint32) []byte {
	if id != 0 {
		dst = binary.AppendUvarint(append(dst, RefMarker), uint64(id))
	}
	return append(dst, RefIdentity(data)...)
}

// ParseMarkedRef returns the transform id, the hash type and the digest an
// encoded reference holds. The id is zero for a reference without a marker.
// The digest aliases data. An encoding with no digest, and a marker with a
// zero id, are malformed.
func ParseMarkedRef(data []byte) (uint32, hash.HashType, []byte, bool) {
	// Read the marker and the transform id of a marked reference.
	var id uint64
	if len(data) != 0 && data[0] == RefMarker {
		var n int
		id, n = binary.Uvarint(data[1:])
		if n <= 0 || n != UvarintLen(id) || id == 0 || id > 1<<32-1 {
			return 0, 0, nil, false
		}
		data = data[1+n:]
	}

	// Read the hash type, which the digest follows.
	hashType, n := binary.Uvarint(data)
	if n <= 0 || n != UvarintLen(hashType) || hashType == 0 || hashType > 1<<31-1 || n == len(data) {
		return 0, 0, nil, false
	}
	return uint32(id), hash.HashType(hashType), data[n:], true //nolint:gosec // id is bounded above
}

// ParseRef returns the hash type and digest an encoded reference holds, which
// name its block whatever transform id the reference carries. The digest
// aliases data. An encoding with no digest is malformed.
func ParseRef(data []byte) (hash.HashType, []byte, bool) {
	_, hashType, digest, ok := ParseMarkedRef(data)
	return hashType, digest, ok
}

// RefIdentity returns the hash type and digest of the encoded reference data
// without its transform id: the bytes that name its block. It aliases data,
// and returns data itself for a reference without a marker.
func RefIdentity(data []byte) []byte {
	if len(data) == 0 || data[0] != RefMarker {
		return data
	}
	_, n := binary.Uvarint(data[1:])
	return data[1+max(n, 0):]
}

// RefTransformID returns the transform id the encoded reference data
// carries, or zero.
func RefTransformID(data []byte) uint32 {
	id, _, _, _ := ParseMarkedRef(data)
	return id
}

// DecodeRef returns the reference encoded in data as a BlockRef that owns its
// digest and carries the transform id of a marked reference, or nil for the
// empty reference.
func DecodeRef(data []byte) *block.BlockRef {
	id, hashType, digest, ok := ParseMarkedRef(data)
	if !ok {
		return nil
	}
	return &block.BlockRef{Hash: hash.NewHash(hashType, append([]byte(nil), digest...)), TransformId: id}
}

// AppendSpilled appends the payload of a spilled value to dst: the value's
// length and the reference of the Blob that holds it.
func AppendSpilled(dst []byte, valueLen int, ref *block.BlockRef) []byte {
	return AppendRef(binary.AppendUvarint(dst, uint64(valueLen)), ref) //nolint:gosec // a length is not negative
}

// ParseSpilled returns the value length and the encoded reference a spilled
// payload holds. A spilled value is longer than SpillFloor and within
// InlineValueLimit, since no other value spills.
func ParseSpilled(payload []byte) (int, []byte, bool) {
	valueLen, n := binary.Uvarint(payload)
	if n <= 0 || n != UvarintLen(valueLen) || valueLen <= SpillFloor || valueLen > InlineValueLimit {
		return 0, nil, false
	}
	return int(valueLen), payload[n:], true
}

// EntryRef returns the encoded reference an entry of the given kind holds in
// its payload, or nil when the entry holds none.
func EntryRef(kind ValueKind, payload []byte) []byte {
	switch kind {
	case KindBlob, KindBlock, KindChild:
		return payload
	case KindSpilled:
		_, ref, _ := ParseSpilled(payload)
		return ref
	default:
		return nil
	}
}

// Decode indexes and checks the encoded page in data without mutating or
// copying data.
func Decode(data []byte) (uint8, []Entry, error) {
	// Read the fixed fields. A page holds at least one entry, and no more
	// than its bytes have room for, so the count fits an int on every
	// platform before it sizes the index.
	if len(data) < FixedSize || len(data) > MaxPageBytes || data[0] != PageFormat {
		return 0, nil, errors.Wrap(ErrMalformedPage, "header")
	}
	rawCount := binary.LittleEndian.Uint32(data[len(data)-4:])
	if rawCount == 0 || uint64(rawCount) > uint64(len(data)/MinEntrySize) {
		return 0, nil, errors.Wrap(ErrMalformedPage, "entry count")
	}

	// Locate the restart array, which leaves room for every entry.
	count := int(rawCount) //nolint:gosec // rawCount is at most len(data)
	restarts := (count + RestartInterval - 1) / RestartInterval
	end := len(data) - 4 - restarts*RestartSize
	if end-HeaderSize < count*MinEntrySize {
		return 0, nil, errors.Wrap(ErrMalformedPage, "entry count")
	}

	// Index every entry, checking that its key follows the previous one and
	// that it is encoded the one way the format allows.
	level := data[1]
	index := make([]Entry, count)
	var prev []byte
	off := HeaderSize
	for i := range index {
		// A restart entry sits at the offset its restart slot records.
		restart := i%RestartInterval == 0
		if restart && binary.LittleEndian.Uint32(data[end+i/RestartInterval*RestartSize:]) != uint32(off) {
			return 0, nil, errors.Wrapf(ErrMalformedPage, "entry %d restart offset", i)
		}

		// Read the entry's shared length, suffix length and tag. Each length
		// is bounded by the page's size before it becomes an int, the tag's
		// with its kind bits set aside.
		var fields [3]uint64
		for f := range fields {
			v, n := binary.Uvarint(data[off:end])
			length := v
			if f == 2 {
				length = v >> KindBits
			}
			if n <= 0 || n != UvarintLen(v) || length > uint64(len(data)) {
				return 0, nil, errors.Wrapf(ErrMalformedPage, "entry %d lengths", i)
			}
			fields[f], off = v, off+n
		}

		// Bound the suffix and the payload one at a time, so their sum is
		// never formed.
		shared, unshared, payloadLen := int(fields[0]), int(fields[1]), int(fields[2]>>KindBits) //nolint:gosec // each length is at most len(data)
		if unshared > end-off || payloadLen > end-off-unshared {
			return 0, nil, errors.Wrapf(ErrMalformedPage, "entry %d overruns page", i)
		}
		// Each field is below MaxPageBytes<<KindBits.
		e := Entry{Suffix: uint32(off), Shared: uint32(shared), Unshared: uint32(unshared), Tag: uint32(fields[2])} //nolint:gosec
		suffix := data[off : off+unshared]
		off += unshared + payloadLen

		// The key is nonempty, greater than the previous key, and shares
		// with it exactly the prefix the entry records.
		if !validKeyStep(prev, shared, suffix, restart) {
			return 0, nil, errors.Wrapf(ErrMalformedPage, "entry %d key", i)
		}
		index[i] = e
		prev = append(prev[:shared], suffix...)

		// The value is of a kind its level holds and is well formed.
		if !validValue(level, e.Kind(), e.Payload(data)) {
			return 0, nil, errors.Wrapf(ErrMalformedPage, "entry %d value", i)
		}
	}

	// The entries end exactly where the restart array begins.
	if off != end {
		return 0, nil, errors.Wrap(ErrMalformedPage, "trailing bytes")
	}
	return level, index, nil
}

// validKeyStep reports whether an entry may follow the key prev with the
// given shared length and suffix. A restart entry stores its whole key, and
// any other entry shares the longest common prefix.
func validKeyStep(prev []byte, shared int, suffix []byte, restart bool) bool {
	switch {
	case len(suffix) == 0 || shared > len(prev):
		return false
	case restart:
		return shared == 0 && (prev == nil || bytes.Compare(prev, suffix) < 0)
	case shared == len(prev):
		return true
	default:
		return suffix[0] > prev[shared]
	}
}

// validValue reports whether a page of the given level may hold a value of
// the given kind and payload.
func validValue(level uint8, kind ValueKind, payload []byte) bool {
	// An internal page holds child references alone, and a leaf none.
	if (level != 0) != (kind == KindChild) {
		return false
	}

	// Check the reference each kind carries.
	switch kind {
	case KindInline:
		return len(payload) <= InlineValueLimit
	case KindBlock:
		if len(payload) == 0 {
			return true
		}
	case KindSpilled:
		_, ref, ok := ParseSpilled(payload)
		if !ok {
			return false
		}
		payload = ref
	case KindBlob, KindChild:
	default:
		return false
	}
	_, _, ok := ParseRef(payload)
	return ok
}

// PageRefs reads data as an encoded page and returns the references it
// holds in entry order, each with its reference id, for a reader that has the
// bytes of a block without its type. It checks data as Decode does and
// returns ErrMalformedPage for bytes that are not exactly one page. The
// references own their digests, and data is neither kept nor changed.
func PageRefs(data []byte) (ids []uint32, refs []*block.BlockRef, err error) {
	// Check the page in place.
	_, index, err := Decode(data)
	if err != nil {
		return nil, nil, err
	}

	// Copy each reference out under its 1-based entry id.
	for i, e := range index {
		if ref := DecodeRef(EntryRef(e.Kind(), e.Payload(data))); ref != nil {
			ids = append(ids, uint32(i)+1) //nolint:gosec // an entry index is below MaxPageBytes
			refs = append(refs, ref)
		}
	}
	return ids, refs, nil
}
