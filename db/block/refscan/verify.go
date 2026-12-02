package refscan

import (
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// Read decodes data with xfrm, when set, and scans the result with
// Hits. It returns the decode error, and opaque for decoded bytes that are
// not a message, which hold no refs a scan can read. A transformer may decode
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
// outside listed whose block held reports, in scan order, and true.
//
// A collector trusts a marked list to name every child, so Verify returns
// false whenever the bytes cannot show that:
//
//   - xfrm does not authenticate, since bytes under another key or transform
//     could then decode and read as a message that names no child;
//   - the bytes do not decode under xfrm, as a block under an object's own
//     transform does not decode under its World's;
//   - the decoded bytes are not a message and listed is not empty, since a
//     list that names children shows the scan cannot read the content (raw
//     bytes with an empty list under an authenticating transform are a
//     childless leaf, such as a blob chunk);
//   - a scanned hash outside listed names a block held does not report, which
//     may be a child a peer still holds or a hash that is not a ref, and only
//     the first keeps a free from taking a block its parent names.
//
// The result keeps every listed ref, so a proof never drops a hold the list
// gives, and it adds a hash only for a block that is present, so a stranger
// never becomes a child the copy must fetch. held receives the hashes outside
// listed as one batch, and is not called when there are none.
//
// The scan finds every ref a type encodes as a BlockRef, as Hits
// describes. A type that encodes a ref any other way would hide that child
// from the proof; debug ref-repair's scan reports such a miss as "typed refs
// the scan missed".
func Verify(
	ctx context.Context,
	xfrm block.Transformer,
	data []byte,
	listed []*block.BlockRef,
	held func(ctx context.Context, refs []*block.BlockRef) ([]bool, error),
) ([]*block.BlockRef, bool, error) {
	// Read only bytes an authenticating transform decodes.
	if !Authenticates(xfrm) {
		return nil, false, nil
	}
	hits, opaque, err := Read(xfrm, slices.Clone(data))
	if err != nil || (opaque && len(listed) != 0) {
		return nil, false, nil
	}

	// Collect the hashes outside the list.
	known := make(map[string]struct{}, len(listed))
	for _, ref := range listed {
		known[refKey(ref)] = struct{}{}
	}
	var extra []*block.BlockRef
	for _, hit := range hits {
		if _, ok := known[refKey(hit.Ref)]; !ok {
			extra = append(extra, hit.Ref)
		}
	}
	if len(extra) == 0 {
		return listed, true, nil
	}

	// Add them only when every one names a present block.
	present, err := held(ctx, extra)
	if err != nil {
		return nil, false, err
	}
	if slices.Contains(present, false) {
		return nil, false, nil
	}
	return append(slices.Clip(listed), extra...), true, nil
}
