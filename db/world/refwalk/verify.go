package refwalk

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
)

// Causes VerifyBlockRefs reports for a read that proves no child list,
// besides the refscan causes of scanned bytes.
const (
	// CauseAbsent is the cause of a block no read resolves.
	CauseAbsent = "absent"
	// CauseUnsure is the cause of a read whose type the walker could not
	// confirm, as Visit.Unsure describes.
	CauseUnsure = "not certainly decoded"
	// CauseUndecodable is the cause of a block that does not decode under
	// its type or its holder's transform.
	CauseUndecodable = "undecodable"
)

// BlockProof is the child list one read proves for its block.
type BlockProof struct {
	// Refs are the walk refs the verified list holds: a typed block's decoded
	// walk refs, none for a leaf, or for a block read by scanning its stored
	// list plus each hash its bytes name outside it that known reports.
	Refs []*block.BlockRef
	// Held are the held-only refs a typed block declares (such as cross-bucket
	// ObjectRef roots), recorded in kindHeld on format 13 stores.
	Held []*block.BlockRef
	// Named are the hashes the block's bytes name outside Refs, on a walk
	// that scans. The rebuild lists each one as a child, held or not, and
	// lets them vouch for a stored child Refs lack, as
	// block_gc.ListRebuild.VerifyNamedAs describes.
	Named []*block.BlockRef
	// Cause is why the read proves no list, one of the Cause constants or
	// a refscan cause, and empty when it proves one.
	Cause string
}

// KnownFunc reports whether a hash a scan found outside a block's stored
// list names a block the Volume or a peer knows, so Refs add it. A caller
// that passes Named to the rebuild lists every such hash anyway, and may use
// known only to count what it finds.
type KnownFunc func(ctx context.Context, hit refscan.Hit) (bool, error)

// VerifyBlockRefs returns the child list the read rd proves, given its
// block's stored list, whether it has one, and known, which a block read
// by scanning asks about each hash outside the list in scan order. A
// typed read needs no list and never calls known.
//
// A block decoded by type proves its decoded refs, with the scan's extra
// hashes as Named. A block read by scanning keeps its whole stored list
// and adds each known hash, as refscan.Prove judges the bytes, with every
// hash outside the list as Named.
//
// Invariant: a proof never drops a child the stored list holds. A typed
// block's list is the stored list's union with Refs and Named, and a
// refused one stays unverified; a scanned block's Refs contain the stored
// list.
func VerifyBlockRefs(ctx context.Context, rd Visit, list []*block.BlockRef, hasList bool, known KnownFunc) (BlockProof, error) {
	// A read that resolved nothing certain proves nothing.
	switch {
	case !rd.Found:
		return BlockProof{Cause: CauseAbsent}, nil
	case rd.Unsure:
		return BlockProof{Cause: CauseUnsure}, nil
	case rd.DecodeErr != nil:
		return BlockProof{Cause: CauseUndecodable}, nil
	case rd.Node.Untyped == "":
		return BlockProof{Refs: rd.Refs, Held: rd.Held, Named: refscan.HitRefs(rd.ScanExtra)}, nil
	}

	// Judge the scanned bytes.
	outside, cause := refscan.Prove(rd.Node.Xfrm, rd.ScanHits, rd.Opaque, list, hasList)
	if cause != "" {
		return BlockProof{Cause: cause}, nil
	}

	// Keep the stored list and add each known hash outside it.
	refs := append([]*block.BlockRef(nil), list...)
	for _, hit := range outside {
		ok, err := known(ctx, hit)
		if err != nil {
			return BlockProof{}, err
		}
		if ok {
			refs = append(refs, hit.Ref)
		}
	}
	return BlockProof{Refs: refs, Named: refscan.HitRefs(outside)}, nil
}

// PartitionAbsentRefs splits refs into walk edges (blocks that exist in the
// store or carry a child list) and held-only edges (absent hashes such as
// content-hash metadata or cross-bucket refs embedded in untyped plugin
// objects). On format 13 stores, demoting absent children of untyped blocks
// to kindHeld keeps them in the union child list while letting unrefScan
// convert them to kindForeign instead of wedging the settle front. On format
// 12 stores, walk and held are unioned identically.
func PartitionAbsentRefs(
	ctx context.Context,
	refs []*block.BlockRef,
	storedExists func(context.Context, []*block.BlockRef) ([]bool, error),
	hasLists func(context.Context, []*block.BlockRef) ([]bool, error),
) (walk, held []*block.BlockRef, err error) {
	// Skip store lookups when there are no refs to partition.
	if len(refs) == 0 {
		return nil, nil, nil
	}
	stored, err := storedExists(ctx, refs)
	if err != nil {
		return nil, nil, err
	}
	var listed []bool
	if hasLists != nil {
		listed, err = hasLists(ctx, refs)
		if err != nil {
			return nil, nil, err
		}
	}

	// Keep stored or listed children as walk edges and demote absent ones to held.
	for i, ref := range refs {
		if stored[i] || (listed != nil && listed[i]) {
			walk = append(walk, ref)
		} else {
			held = append(held, ref)
		}
	}
	return walk, held, nil
}
