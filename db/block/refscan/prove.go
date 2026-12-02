package refscan

import (
	"github.com/s4wave/spacewave/db/block"
)

// Causes Prove reports for scanned bytes that prove no child list.
const (
	// CauseOpaqueUnlisted is the cause of scanned bytes that are not a
	// message and have no stored list to preserve.
	CauseOpaqueUnlisted = "not a message, without a stored list"
	// CauseOpaqueUnauthenticated is the cause of scanned bytes that are not
	// a message under a transform that cannot prove them.
	CauseOpaqueUnauthenticated = "not a message, under a transform that does not authenticate"
	// CauseOpaqueListed is the cause of scanned bytes that are not a
	// message while the stored list names children they cannot account for.
	CauseOpaqueListed = "not a message, with a stored list that names children"
)

// Prove judges what a scan of a block's decoded bytes proves without its
// type: hits and opaque as Read returns them under xfrm, given the block's
// stored list listed and whether it has one. It returns the hits outside
// listed, in scan order, which the proven list holds when their blocks are
// held, or a Cause constant when the bytes prove no list.
//
// The proven list is listed plus each hit outside it whose block the
// Volume holds, as block_gc.ListRebuild.VerifyNamedAs adds them. A hash
// that is no ref can then only add a holder, which keeps a block longer,
// and a block the Volume does not hold has nothing to free. Raw bytes that
// are not a message prove a list only when they are a childless block:
// under an authenticating transform with an empty stored list, such as a
// blob chunk. A caller that may not trust a message under a transform that
// does not authenticate, such as a collector that guesses the transform,
// refuses it before calling Prove.
func Prove(xfrm block.Transformer, hits []Hit, opaque bool, listed []*block.BlockRef, hasList bool) ([]Hit, string) {
	// Refuse raw bytes the scan cannot read unless they are a childless
	// block.
	if opaque {
		switch {
		case !hasList:
			return nil, CauseOpaqueUnlisted
		case !Authenticates(xfrm):
			return nil, CauseOpaqueUnauthenticated
		case len(listed) != 0:
			return nil, CauseOpaqueListed
		}
	}

	// Keep the hits outside the stored list.
	in := make(map[string]struct{}, len(listed))
	for _, ref := range listed {
		in[refKey(ref)] = struct{}{}
	}
	var outside []Hit
	for _, hit := range hits {
		if _, ok := in[refKey(hit.Ref)]; !ok {
			outside = append(outside, hit)
		}
	}
	return outside, ""
}

// HitRefs returns the refs of hits.
func HitRefs(hits []Hit) []*block.BlockRef {
	refs := make([]*block.BlockRef, len(hits))
	for i, hit := range hits {
		refs[i] = hit.Ref
	}
	return refs
}
