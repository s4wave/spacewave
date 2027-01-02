package refscan

import (
	"bytes"
	"slices"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/net/hash"
)

// Children is what a block's decoded bytes say of its children without its
// type.
type Children struct {
	// Refs are the refs the bytes hold, as Hits returns them, each with the
	// transform id the bytes give it.
	Refs []*block.BlockRef
	// digests are the hashes the bytes hold only as a plain hash.Hash field,
	// such as the content hash of a file.
	digests map[block.RefKey]struct{}
	// holders are the encoded messages that hold each ref as their first field.
	holders map[block.RefKey][][]byte
}

// Holders returns the encoded messages in the block that hold ref as field 1, as
// a bucket.ObjectRef holds its root beside the transform that reads it. They may
// alias the bytes read.
func (c *Children) Holders(ref *block.BlockRef) [][]byte {
	return c.holders[ref.Key()]
}

// ReadChildren decodes data with xfrm, when set, and reads the children the
// bytes name. It returns false when the bytes do not decode or are neither a
// message nor a page tree page, and so say nothing of the children. It leaves
// data as it is.
func ReadChildren(xfrm block.Transformer, data []byte) (*Children, bool) {
	// Decode a copy, since a transformer may decode in place.
	if xfrm != nil {
		var err error
		if data, err = xfrm.DecodeBlock(slices.Clone(data)); err != nil {
			return nil, false
		}
	}

	// Read the refs, then the plain hashes that are not also refs.
	hits, ok := Hits(data)
	if !ok {
		return nil, false
	}
	c := &Children{Refs: make([]*block.BlockRef, len(hits))}
	for i, hit := range hits {
		c.Refs[i] = hit.Ref
	}
	c.readHashes(data)
	return c, true
}

// ReadUndeclared reads the children that data, the decoded bytes of blk, names
// beside declared, the refs its type declares. A ref in the user's bytes that blk
// holds is no child: those of its BlockWithUserBytes fields, and all of a
// ByteSlice. It returns false as ReadChildren does.
func ReadUndeclared(blk any, declared block.Edges, data []byte) (*Children, bool) {
	// Read the bytes.
	kids, ok := ReadChildren(nil, data)
	if !ok {
		return nil, false
	}
	if _, raw := blk.(*byteslice.ByteSlice); raw {
		kids.Refs = nil
	}
	if len(kids.Refs) == 0 {
		return kids, true
	}

	// Take out the declared refs.
	known := make(map[block.RefKey]struct{}, len(declared.Walk)+len(declared.Held))
	for _, ref := range slices.Concat(declared.Walk, declared.Held) {
		known[ref.Key()] = struct{}{}
	}
	dropKnown := func(refs []*block.BlockRef) []*block.BlockRef {
		return slices.DeleteFunc(refs, func(ref *block.BlockRef) bool {
			_, ok := known[ref.Key()]
			return ok
		})
	}
	kids.Refs = dropKnown(kids.Refs)
	if len(kids.Refs) == 0 {
		return kids, true
	}

	// Read what is left again with the user's bytes zeroed. Bytes shorter than a
	// ref hold none.
	masked := data
	for _, user := range block.UserBytes(blk) {
		if len(user) < minRefSize {
			continue
		}
		for off := 0; ; off += len(user) {
			i := bytes.Index(masked[off:], user)
			if i < 0 {
				break
			}
			if &masked[0] == &data[0] {
				masked = bytes.Clone(data)
			}
			off += i
			clear(masked[off : off+len(user)])
		}
	}
	if &masked[0] == &data[0] {
		return kids, true
	}
	if outside, ok := ReadChildren(nil, masked); ok {
		kids.Refs = dropKnown(outside.Refs)
	}
	return kids, true
}

// minRefSize is the size of the smallest encoded BlockRef a store holds: two
// bytes of tag and length, four of the hash's fields and its digest.
const minRefSize = 2 + 4 + 32

// IsDigest reports whether the bytes hold the hash of ref as plain data and
// nowhere as a ref, which shows that ref is no child of the block.
func (c *Children) IsDigest(ref *block.BlockRef) bool {
	_, ok := c.digests[ref.Key()]
	return ok
}

// DropDigests returns the listed refs without the ones that are plain digests. A
// scan before 2026-12-10 took a plain digest for a child. It returns listed
// itself when it drops none.
func (c *Children) DropDigests(listed []*block.BlockRef) []*block.BlockRef {
	if !slices.ContainsFunc(listed, c.IsDigest) {
		return listed
	}
	return slices.DeleteFunc(slices.Clone(listed), c.IsDigest)
}

// Correct returns the children of a block whose store lists listed: each listed
// ref but the plain digests, then each ref of the bytes the list lacks, since a
// list written by type may lack a child its type did not declare. A listed ref
// the bytes do not show stays, as a type may encode a ref in a form the scan
// does not read. It returns listed itself when nothing changes.
func (c *Children) Correct(listed []*block.BlockRef) []*block.BlockRef {
	// Drop the digests, then add the refs the list lacks.
	out := c.DropDigests(listed)
	have := make(map[block.RefKey]struct{}, len(out))
	for _, ref := range out {
		have[ref.Key()] = struct{}{}
	}
	out = slices.Clip(out)
	for _, ref := range c.Refs {
		if _, ok := have[ref.Key()]; !ok {
			out = append(out, ref)
		}
	}
	return out
}

// readHashes sets digests to the hashes that the message data holds as a hash.Hash
// field outside a BlockRef, less those it also holds in a BlockRef. A hash of any
// type counts, so a Git object ID does. It sets holders too.
func (c *Children) readHashes(data []byte) {
	// Collect both kinds.
	c.holders = make(map[block.RefKey][][]byte)
	refs, plain := make(map[block.RefKey]struct{}), make(map[block.RefKey]struct{})
	key := func(typ hash.HashType, digest []byte) block.RefKey {
		return block.NewBlockRef(hash.NewHash(typ, bytes.Clone(digest))).Key()
	}
	var read func(b []byte, depth int)
	read = func(b []byte, depth int) {
		// Take a ref or a hash whole, and look for more in anything else.
		if typ, digest, _, ok := refShape(b); ok {
			refs[key(typ, digest)] = struct{}{}
			return
		}
		if typ, digest, ok := hashShape(b); ok {
			plain[key(typ, digest)] = struct{}{}
			return
		}
		if depth == 0 || len(b) == 0 || !wellFormed(b) {
			return
		}
		if first, _, _ := nextField(b); b[0] == 0x0a {
			if typ, digest, _, ok := refShape(first); ok {
				k := key(typ, digest)
				c.holders[k] = append(c.holders[k], b)
			}
		}
		for rest := b; len(rest) != 0; {
			var body []byte
			body, rest, _ = nextField(rest)
			read(body, depth-1)
		}
	}
	read(data, scanDepth)

	// Leave out the hashes that are refs elsewhere in the bytes.
	for k := range refs {
		delete(plain, k)
	}
	c.digests = plain
}

// wellFormed reports whether b reads as the fields of one message.
func wellFormed(b []byte) bool {
	for len(b) != 0 {
		var ok bool
		if _, b, ok = nextField(b); !ok {
			return false
		}
	}
	return true
}

// nextField reads one field from the front of b and returns what follows it,
// with the bytes of a length-delimited field and nil for a scalar.
func nextField(b []byte) (body, rest []byte, ok bool) {
	// Read the tag.
	tag, n := scanVarint(b)
	if n == 0 || tag>>3 == 0 {
		return nil, nil, false
	}
	b = b[n:]

	// Take the field by its wire type.
	var size int
	switch tag & 7 {
	case 0:
		if _, size = scanVarint(b); size == 0 {
			return nil, nil, false
		}
	case 1:
		size = 8
	case 5:
		size = 4
	case 2:
		return scanBytes(b)
	default:
		return nil, nil, false
	}
	if len(b) < size {
		return nil, nil, false
	}
	return nil, b[size:], true
}
