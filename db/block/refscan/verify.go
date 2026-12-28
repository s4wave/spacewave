package refscan

import (
	"context"
	"slices"
	"sync"

	"github.com/s4wave/spacewave/db/block"
)

// maxScanScratchCap bounds the size of pooled decrypt scratch buffers so an
// unusually large block does not pin excess memory in the pool.
const maxScanScratchCap = 2 << 20

// scanScratchBuf wraps a reusable byte slice for temporary block decryption.
type scanScratchBuf struct {
	b []byte
}

// scanScratchPool reuses decrypt output buffers across refscan.Read calls.
// Hits copies every extracted digest out of the decoded buffer before Read
// returns, so pooled buffers are never retained by callers.
var scanScratchPool = sync.Pool{
	New: func() any { return &scanScratchBuf{} },
}

// allocDecoder is optionally implemented by transformers that accept a
// caller-provided output buffer allocator for DecodeBlock.
type allocDecoder interface {
	// DecodeBlockWithAlloc decodes data into buffers that alloc makes.
	DecodeBlockWithAlloc(data []byte, alloc func(int) []byte) ([]byte, error)
}

// Read decodes data with xfrm, when set, and scans the result with
// Hits. It returns the decode error, and opaque for decoded bytes that are
// neither a message nor a page tree page, which hold no refs a scan can read. A transformer may decode
// in place, so a caller that keeps data passes a copy.
func Read(xfrm block.Transformer, data []byte) (hits []Hit, opaque bool, err error) {
	// Decode into a pooled scratch buffer when xfrm supports caller allocation.
	if xfrm != nil {
		if ad, ok := xfrm.(allocDecoder); ok {
			scratch := scanScratchPool.Get().(*scanScratchBuf)
			used := false
			alloc := func(n int) []byte {
				// Use the pooled buffer at most once so multi-step transforms
				// cannot overwrite an earlier step's output buffer.
				if used || n > maxScanScratchCap {
					return make([]byte, n)
				}
				used = true
				if cap(scratch.b) < n {
					scratch.b = make([]byte, n)
				}
				return scratch.b[:n]
			}
			data, err = ad.DecodeBlockWithAlloc(data, alloc)
			if err != nil {
				scanScratchPool.Put(scratch)
				return nil, false, err
			}
			hits, ok := Hits(data)
			scanScratchPool.Put(scratch)
			return hits, !ok, nil
		}
		if data, err = xfrm.DecodeBlock(data); err != nil {
			return nil, false, err
		}
	}

	// Scan the decoded bytes and report whether they were opaque.
	hits, ok := Hits(data)
	return hits, !ok, nil
}

// Authenticates reports whether xfrm proves the bytes it decodes, so bytes
// under another key or transform fail to decode instead of reading as
// different content. A nil transform authenticates nothing.
func Authenticates(xfrm block.Transformer) bool {
	auth, ok := xfrm.(interface{ Authenticates() bool })
	return ok && auth.Authenticates()
}

// readHead reads data as Read does under the first conf of xfrm's head that
// authenticates and decodes it, and returns that conf's transformer. The
// current conf is tried first, so a head that never switched its conf, or a
// block under the current one, costs one decode. A block under an earlier
// conf costs one failed decode per conf tried before its own.
func readHead(xfrm block.Transformer, data []byte) (block.Transformer, []Hit, bool, bool) {
	// List the confs of the head.
	members, err := block.HeadTransformers(xfrm)
	if err != nil {
		return nil, nil, false, false
	}

	// Decode a copy under each authenticating conf until one reads it.
	for _, member := range members {
		if !Authenticates(member) {
			continue
		}
		hits, opaque, err := Read(member, slices.Clone(data))
		if err == nil {
			return member, hits, opaque, true
		}
	}
	return nil, nil, false, false
}

// Verify proves the child list of one block from its stored bytes, for a
// writer that copies a block whose source only listed its refs, such as a
// peer's answer, into a Volume that frees. It decodes a copy of data with
// xfrm, or with an earlier conf of xfrm's head, scans it with Read, and
// returns listed plus each scanned hash
// outside listed, as Prove judges them given whether the block has a list,
// hasList, and true.
//
// A collector trusts a marked list to name every child, so Verify returns
// false whenever the bytes cannot show that:
//
//   - xfrm does not authenticate, since bytes under another key or transform
//     could then decode and read as a message that names no child;
//   - the bytes do not decode under xfrm, as a block under an object's own
//     transform does not decode under its World's;
//   - Prove refuses the bytes, as raw bytes with a non-empty list;
//   - a scanned hash outside listed names a block held does not report.
//
// The last is stricter than the settle's front proof, which lists such a
// hash and leaves it owed on the front: a copy fetches the children its
// list names, so it would try to fetch a hash that is not a ref.
//
// The scan finds every ref a type encodes as a BlockRef, and every ref of a
// page tree page, as Hits describes. A type that encodes a ref any other way
// would hide that child
// from the proof; debug ref-repair's scan reports such a miss as "typed refs
// the scan missed".
func Verify(
	ctx context.Context,
	xfrm block.Transformer,
	data []byte,
	listed []*block.BlockRef,
	hasList bool,
	held func(ctx context.Context, refs []*block.BlockRef) ([]bool, error),
) ([]*block.BlockRef, bool, error) {
	// Read only bytes an authenticating transform decodes. A block of a
	// head with earlier transform confs reads under the conf that wrote it,
	// which the bytes alone do not name, so each conf is tried in turn.
	xfrm, hits, opaque, ok := readHead(xfrm, data)
	if !ok {
		return nil, false, nil
	}

	// Prove the list, and add the hashes outside it only when every one
	// names a present block.
	outside, cause := Prove(xfrm, hits, opaque, listed, hasList)
	if cause != "" {
		return nil, false, nil
	}
	if len(outside) == 0 {
		return listed, true, nil
	}
	extra := HitRefs(outside)
	present, err := held(ctx, extra)
	if err != nil || slices.Contains(present, false) {
		return nil, false, err
	}
	return append(slices.Clip(listed), extra...), true, nil
}
