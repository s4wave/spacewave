package packcopy_world

import (
	"bytes"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// digestField begins the digest of a marshaled 32-byte hash: its tag and its
// length. The hash type's tag and value come before it.
var digestField = []byte{0x12, 32}

// namedRefs returns the 32-byte block hashes that appear in data, the plain
// bytes of a block, in the encoding of a BlockRef, less those in known. It needs
// no type, so it finds a child that decoding by a wrong type hides. A hash found
// may be no ref at all, such as a digest the block keeps as data.
func namedRefs(data []byte, known map[block.RefKey]struct{}) []*block.BlockRef {
	var out []*block.BlockRef
	seen := make(map[block.RefKey]struct{})
	for off := 0; ; {
		// Find the next digest.
		i := bytes.Index(data[off:], digestField)
		if i < 0 {
			return out
		}
		at := off + i
		off = at + 1
		end := at + len(digestField) + 32
		if at < 2 || end > len(data) || data[at-2] != 0x08 {
			continue
		}

		// Take it with a hash type of that size.
		typ := hash.HashType(data[at-1])
		if typ != hash.HashType_HashType_SHA256 && typ != hash.HashType_HashType_BLAKE3 {
			continue
		}
		ref := &block.BlockRef{Hash: &hash.Hash{HashType: typ, Hash: bytes.Clone(data[at+len(digestField) : end])}}
		key := ref.Key()
		if _, ok := known[key]; ok {
			continue
		}
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, ref)
		}
	}
}
