// Package refscan reads the block refs in a block's bytes without its type,
// and proves a listed child list from them.
package refscan

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// emptySHA256 and emptyBLAKE3 are the digests of an empty 0-byte payload.
// Spacewave never stores an empty block (db/block/block.go), so these digests
// in a message are content hashes, never stored block references.
var (
	emptySHA256 = sha256.Sum256(nil)
	emptyBLAKE3 = [32]byte{
		0xaf, 0x13, 0x49, 0xb9, 0xf5, 0xf9, 0xa1, 0xa6,
		0xa0, 0x40, 0x4d, 0xea, 0x36, 0xdc, 0xc9, 0x49,
		0x9b, 0xcb, 0x25, 0xc9, 0xad, 0xc1, 0x12, 0xb7,
		0xcc, 0x9a, 0x93, 0xca, 0xe4, 0x1f, 0x32, 0x62,
	}
)

// scanDepth bounds how deep Hits reads nested messages, well past the
// nesting of any block type.
const scanDepth = 32

// Hit is one hash a scan found.
type Hit struct {
	// Ref is the hash as a block ref.
	Ref *block.BlockRef
	// Path is the field numbers from the message down to the field holding
	// the hash, joined by dots. In a page tree page it is "page." and the
	// reference id of the entry holding the hash.
	Path string
}

// Hits reads data as a protobuf message of unknown type and returns
// every block.BlockRef it holds at any depth, each once, in the order the
// bytes hold them, with the path of the first field holding it: each
// length-delimited field whose bytes are exactly a block.BlockRef (field 1
// holding a SHA-256 or BLAKE3 hash.Hash of a non-empty payload, and after it
// the transform id of a ref that carries one). Bare hash.Hash fields (such as
// Git content hashes) do not match. A hit's ref carries the transform id the
// bytes give it, so a reader that follows the ref decodes its block under the
// conf it names. The id is no part of the hash a hit is kept or compared by.
//
// Bytes that are not a message are read as a page tree page
// (db/kvtx/block/pagetree), which holds its refs in its own binary layout:
// Hits returns each ref of a well-formed page once, in entry order, with the
// path "page." and the entry's reference id. It reports false when data is
// neither a well-formed message nor a well-formed page of block-store
// hashes, as raw bytes are not.
//
// The result holds every ref a typed decode of the same bytes extracts, as
// long as the type encodes its refs as BlockRefs or is a page tree page, and
// may hold more only if another single-field submessage happens to share
// BlockRef's wire encoding.
func Hits(data []byte) ([]Hit, bool) {
	// Handle a top-level BlockRef message directly.
	if typ, digest, id, ok := scanBlockRef(data); ok {
		ref := &block.BlockRef{Hash: &hash.Hash{HashType: typ, Hash: bytes.Clone(digest)}, TransformId: id}
		return []Hit{{Ref: ref, Path: "1"}}, true
	}

	// Keep each BlockRef once.
	var out []Hit
	seen := make(map[string]struct{})
	ok := scanMessage(data, scanDepth, nil, func(typ hash.HashType, digest []byte, id uint32, path []uint64) {
		// Skip a hash already kept, and copy the digest out of data.
		key := scanKey(typ, digest)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		ref := &block.BlockRef{Hash: &hash.Hash{HashType: typ, Hash: bytes.Clone(digest)}, TransformId: id}
		out = append(out, Hit{Ref: ref, Path: scanPath(path)})
	})
	if !ok {
		// Bytes that are no message may be a page tree page.
		return pageHits(data)
	}
	return out, true
}

// scanPath joins field numbers with dots.
func scanPath(path []uint64) string {
	var b strings.Builder
	for i, field := range path {
		if i != 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.FormatUint(field, 10))
	}
	return b.String()
}

// Compare scans data and returns the refs among refs the scan does not
// find, each once, and the hashes it finds that are not among refs.
func Compare(refs []*block.BlockRef, data []byte) (missed []*block.BlockRef, extra []Hit) {
	// Index the scanned hashes.
	scanned, _ := Hits(data)
	seen := make(map[string]struct{}, len(scanned))
	for _, hit := range scanned {
		seen[refKey(hit.Ref)] = struct{}{}
	}

	// Take each typed ref once, since a block may reference one child
	// twice, and keep those the scan did not find.
	typed := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		key := refKey(ref)
		if _, dup := typed[key]; dup {
			continue
		}
		typed[key] = struct{}{}
		if _, ok := seen[key]; !ok {
			missed = append(missed, ref)
		}
	}

	// Keep the scanned hashes no typed ref references.
	for _, hit := range scanned {
		if _, ok := typed[refKey(hit.Ref)]; !ok {
			extra = append(extra, hit)
		}
	}
	return missed, extra
}

// refKey identifies a ref's hash as scanKey does.
func refKey(ref *block.BlockRef) string {
	return scanKey(ref.GetHash().GetHashType(), ref.GetHash().GetHash())
}

// scanKey identifies a hash by its type and digest.
func scanKey(typ hash.HashType, digest []byte) string {
	return string(rune(typ)) + string(digest)
}

// scanShapeMax bounds the outline Shape returns.
const scanShapeMax = 1200

// Shape outlines data as the scan reads it, with no content: each field
// as its number and wire type, a length-delimited field with its length, a
// hash as H and its type, a nested message in braces, and "!" where the
// bytes stop reading as a message. Bytes that are a page tree page outline
// as "page" and each entry reference as its id and hash type. It says why a
// scan missed a ref.
func Shape(data []byte) string {
	// Outline a page tree page by its references.
	if shape, ok := pageShape(data); ok {
		return shape
	}

	// Outline anything else as a message.
	var b strings.Builder
	scanShape(&b, data, scanDepth)
	return b.String()
}

// scanShape writes the outline of b's fields and reports whether b is
// well-formed.
func scanShape(out *strings.Builder, b []byte, depth int) bool {
	for len(b) != 0 {
		// Stop at the bound, and at a tag that does not read.
		if out.Len() > scanShapeMax {
			out.WriteString(" ...")
			return true
		}
		tag, n := scanVarint(b)
		if n == 0 || tag>>3 == 0 {
			out.WriteString(" !tag")
			return false
		}
		b = b[n:]
		out.WriteString(" " + strconv.FormatUint(tag>>3, 10))

		// Outline a scalar by its wire type.
		var skip int
		switch tag & 7 {
		case 0:
			_, skip = scanVarint(b)
			out.WriteString(":v")
		case 1:
			skip = 8
			out.WriteString(":f8")
		case 5:
			skip = 4
			out.WriteString(":f4")
		case 2:
		default:
			out.WriteString(":!wire" + strconv.FormatUint(tag&7, 10))
			return false
		}
		if tag&7 != 2 {
			if skip == 0 || len(b) < skip {
				out.WriteString("!")
				return false
			}
			b = b[skip:]
			continue
		}

		// Outline a length-delimited field by what its bytes read as.
		body, rest, ok := scanBytes(b)
		if !ok {
			out.WriteString(":L!")
			return false
		}
		b = rest
		out.WriteString(":L" + strconv.Itoa(len(body)))
		if typ, _, ok := scanHash(body); ok {
			out.WriteString("=H" + strconv.FormatInt(int64(typ), 10))
			continue
		}
		if depth == 0 || len(body) == 0 {
			continue
		}
		var nested strings.Builder
		if scanShape(&nested, body, depth-1) {
			out.WriteString("{" + nested.String() + " }")
		}
	}
	return true
}

// scanBytes reads a length-delimited field's bytes from the front of b and
// returns them with what follows them. It reports false when the length is
// malformed or runs past the end of b.
func scanBytes(b []byte) (body, rest []byte, ok bool) {
	size, n := scanVarint(b)
	if n == 0 || size > uint64(len(b)-n) { //nolint:gosec // n is at most len(b).
		return nil, nil, false
	}
	end := n + int(size) //nolint:gosec // size is at most len(b)-n.
	return b[n:end], b[end:], true
}

// scanMessage reads b as the fields of one message and calls found with each
// hash in it and the path of its field under path, descending at most depth
// levels, with the transform id of the ref that holds the hash. It reports
// false when b is not well-formed. Hashes found before
// the malformed field were still passed to found, so a caller reading a
// nested field buffers them.
func scanMessage(b []byte, depth int, path []uint64, found func(typ hash.HashType, digest []byte, id uint32, path []uint64)) bool {
	for len(b) != 0 {
		// Read the field's tag.
		tag, n := scanVarint(b)
		if n == 0 || tag>>3 == 0 {
			return false
		}
		b = b[n:]

		// Skip a scalar, and take the bytes of a length-delimited field.
		switch tag & 7 {
		case 0:
			_, n := scanVarint(b)
			if n == 0 {
				return false
			}
			b = b[n:]
			continue
		case 1:
			if len(b) < 8 {
				return false
			}
			b = b[8:]
			continue
		case 5:
			if len(b) < 4 {
				return false
			}
			b = b[4:]
			continue
		case 2:
		default:
			return false
		}
		body, rest, ok := scanBytes(b)
		if !ok {
			return false
		}
		b = rest

		// Report a BlockRef, and otherwise the BlockRefs of a nested message.
		// A field that is not a message, or a bare hash.Hash field, reports
		// nothing.
		at := append(slices.Clone(path), tag>>3)
		if typ, digest, id, ok := scanBlockRef(body); ok {
			found(typ, digest, id, append(at, 1))
			continue
		}
		if depth == 0 {
			continue
		}
		type hit struct {
			typ    hash.HashType
			digest []byte
			id     uint32
			path   []uint64
		}
		var hits []hit
		nested := scanMessage(body, depth-1, at, func(typ hash.HashType, digest []byte, id uint32, path []uint64) {
			hits = append(hits, hit{typ, digest, id, path})
		})
		if nested {
			for _, h := range hits {
				found(h.typ, h.digest, h.id, h.path)
			}
		}
	}
	return true
}

// scanBlockRef reads b as exactly a block.BlockRef: field 1 holding a
// block-store hash.Hash, then field 2 holding a nonzero transform id when the
// ref carries one, and nothing more. It returns the id, or zero. Bare
// hash.Hash fields do not match.
func scanBlockRef(b []byte) (hash.HashType, []byte, uint32, bool) {
	typ, digest, id, ok := refShape(b)
	if !ok || !storeHash(typ, digest) {
		return 0, nil, 0, false
	}
	return typ, digest, id, true
}

// refShape reads b as scanBlockRef does, whatever the type of its hash.
func refShape(b []byte) (hash.HashType, []byte, uint32, bool) {
	// Read the hash field, which every encoder writes first.
	if len(b) < 6 || b[0] != 0x0a || int(b[1]) > len(b)-2 {
		return 0, nil, 0, false
	}
	end := 2 + int(b[1])
	typ, digest, ok := hashShape(b[2:end])
	if !ok {
		return 0, nil, 0, false
	}

	// A ref without a transform id ends with its hash.
	rest := b[end:]
	if len(rest) == 0 {
		return typ, digest, 0, true
	}

	// Read the transform id, the one field that may follow the hash.
	id, n := scanVarint(rest[1:])
	if rest[0] != 0x10 || n == 0 || n != len(rest)-1 || id == 0 || id > 1<<32-1 {
		return 0, nil, 0, false
	}
	return typ, digest, uint32(id), true
}

// scanHash reads b as exactly a hash.Hash: its type, then a digest of that
// type's length, and nothing more.
// It accepts only a hash a block store holds.
func scanHash(b []byte) (hash.HashType, []byte, bool) {
	typ, digest, ok := hashShape(b)
	if !ok || !storeHash(typ, digest) {
		return 0, nil, false
	}
	return typ, digest, true
}

// hashShape reads b as scanHash does, whatever the hash's type.
func hashShape(b []byte) (hash.HashType, []byte, bool) {
	// Read the two fields in the order every encoder writes them.
	if len(b) < 4 || b[0] != 0x08 || b[2] != 0x12 || int(b[3]) != len(b)-4 {
		return 0, nil, false
	}
	return hash.HashType(b[1]), b[4:], true
}

// storeHash reports whether a hash names a stored block: a block-store hash
// type with a digest of the type's length that is not an empty payload's,
// since empty blocks are never stored. SHA-1 is used only for Git object IDs
// (HashType_SHA1), never for Spacewave block refs.
func storeHash(typ hash.HashType, digest []byte) bool {
	switch typ {
	case hash.HashType_HashType_SHA256:
		return len(digest) == 32 && !bytes.Equal(digest, emptySHA256[:])
	case hash.HashType_HashType_BLAKE3:
		return len(digest) == 32 && !bytes.Equal(digest, emptyBLAKE3[:])
	default:
		return false
	}
}

// scanVarint reads a varint from the start of b and returns it with its
// length, or a zero length when b holds none.
func scanVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}
