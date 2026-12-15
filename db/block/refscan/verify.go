package refscan

import (
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// Read decodes data with xfrm, when set, and scans the result with
// Hits. It returns the decode error, and opaque for decoded bytes that are
// neither a message nor a page tree page, which hold no refs a scan can read. A transformer may decode
// in place, so a caller that keeps data passes a copy.
func Read(xfrm block.Transformer, data []byte) (hits []Hit, opaque bool, err error) {
	if xfrm != nil {
		if data, err = xfrm.DecodeBlock(data); err != nil {
			return nil, false, err
		}
	}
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

// Verify proves the child list of one block from its stored bytes, for a
// writer that copies a block whose source only listed its refs, such as a
// peer's answer, into a Volume that frees. It decodes a copy of data with
// xfrm, scans it with Read, and returns listed plus each scanned hash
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
	// Read only bytes an authenticating transform decodes.
	if !Authenticates(xfrm) {
		return nil, false, nil
	}
	hits, opaque, err := Read(xfrm, slices.Clone(data))
	if err != nil {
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
