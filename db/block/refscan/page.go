package refscan

import (
	"strconv"

	"github.com/s4wave/spacewave/db/block"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// pagePath is the path prefix of a hit in a page tree page. The reference id
// of the entry holding the hash follows it.
const pagePath = "page."

// pageHits reads data as a page tree page, which encodes its refs as a hash
// type and a digest in its own binary layout and not as BlockRef messages.
// It returns every ref the page holds, each once, in entry order, with a path
// naming the entry's reference id. It reports false for bytes that are not
// exactly one well-formed page, and for a page holding a ref that is not a
// block-store hash, since a typed decode would follow a ref this scan cannot
// vouch for.
//
// A page starts with its format byte, which reads as a protobuf tag of field
// 0, so no bytes are both a page and a message.
func pageHits(data []byte) ([]Hit, bool) {
	// Decode the page strictly, as the tree does.
	ids, refs, err := kvtx_block_pagetree.PageRefs(data)
	if err != nil {
		return nil, false
	}

	// Keep each ref once, and refuse the page when any ref is not a hash a
	// block store holds.
	out := make([]Hit, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for i, ref := range refs {
		if !storeRef(ref) {
			return nil, false
		}
		key := refKey(ref)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, Hit{Ref: ref, Path: pagePath + strconv.FormatUint(uint64(ids[i]), 10)})
	}
	return out, true
}

// storeRef reports whether ref holds a hash a block store holds.
func storeRef(ref *block.BlockRef) bool {
	return storeHash(ref.GetHash().GetHashType(), ref.GetHash().GetHash())
}

// pageShape outlines data as a page tree page: its entry references by id
// with their hash types. It reports false for bytes that are not a page.
func pageShape(data []byte) (string, bool) {
	// Decode the page strictly, as the tree does.
	ids, refs, err := kvtx_block_pagetree.PageRefs(data)
	if err != nil {
		return "", false
	}

	// List each reference by its id and hash type, within the bound.
	out := " page"
	for i, ref := range refs {
		if len(out) > scanShapeMax {
			return out + " ...", true
		}
		out += " " + strconv.FormatUint(uint64(ids[i]), 10) + "=H" + strconv.FormatInt(int64(ref.GetHash().GetHashType()), 10)
	}
	return out, true
}
