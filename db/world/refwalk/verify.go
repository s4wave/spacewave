package refwalk

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
)

// Causes VerifyBlockRefs reports for a read that proves no child list.
const (
	// CauseAbsent is the cause of a block no read resolves.
	CauseAbsent = "absent"
	// CauseUnsure is the cause of a read whose type the walker could not
	// confirm, as Visit.Unsure describes.
	CauseUnsure = "not certainly decoded"
	// CauseUndecodable is the cause of a block that does not decode under
	// its type or its holder's transform.
	CauseUndecodable = "undecodable"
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

// BlockProof is the child list one read proves for its block.
type BlockProof struct {
	// Refs are the refs the verified list holds: a typed block's decoded
	// refs, none for a leaf, or for a block read by scanning its stored
	// list and each hash its bytes name that known reports.
	Refs []*block.BlockRef
	// Named are the hashes a typed block's bytes name outside Refs, on a
	// walk that scans. They vouch for a stored child Refs lack and never
	// enter a list, as block_gc.ListRebuild.VerifyNamedAs describes.
	Named []*block.BlockRef
	// Cause is why the read proves no list, one of the Cause constants,
	// and empty when it proves one.
	Cause string
}

// KnownFunc reports whether a hash a scan found outside a block's stored
// list names a block the Volume or a peer knows, so the verified list may
// add it.
type KnownFunc func(ctx context.Context, hit refscan.Hit) (bool, error)

// VerifyBlockRefs returns the child list the read rd proves, given its
// block's stored list, whether it has one, and known, which a block read
// by scanning asks about each hash outside the list in scan order. A
// typed read needs no list and never calls known.
//
// A block decoded by type proves its decoded refs, with the scan's extra
// hashes as Named. A block read by scanning keeps its whole stored list
// and adds each known hash, ignoring a hash nothing knows, since a hash
// that is no ref must not become a child. Its bytes prove a list only when
// they read as a message, or as raw bytes under an authenticating
// transform with an empty stored list, which together mark a childless
// block such as a blob chunk.
//
// Invariant: a proof never drops a child the stored list holds. A typed
// block's list is the stored list's union with Refs, and a refused one
// stays unverified; a scanned block's Refs contain the stored list.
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
		return typedProof(rd), nil
	}

	// Refuse raw bytes the scan cannot read unless they are a childless
	// block.
	if rd.Opaque {
		switch {
		case !hasList:
			return BlockProof{Cause: CauseOpaqueUnlisted}, nil
		case !refscan.Authenticates(rd.Node.Xfrm):
			return BlockProof{Cause: CauseOpaqueUnauthenticated}, nil
		case len(list) != 0:
			return BlockProof{Cause: CauseOpaqueListed}, nil
		}
	}

	// Keep the stored list and add each known hash outside it.
	listed := make(map[string]struct{}, len(list))
	for _, child := range list {
		listed[child.MarshalString()] = struct{}{}
	}
	refs := append([]*block.BlockRef(nil), list...)
	for _, hit := range rd.ScanHits {
		if _, ok := listed[hit.Ref.MarshalString()]; ok {
			continue
		}
		ok, err := known(ctx, hit)
		if err != nil {
			return BlockProof{}, err
		}
		if ok {
			refs = append(refs, hit.Ref)
		}
	}
	return BlockProof{Refs: refs}, nil
}

// typedProof returns the proof of a block decoded by type: its refs, none
// for a leaf, and the hashes a scan found outside them as Named.
func typedProof(rd Visit) BlockProof {
	proof := BlockProof{Refs: rd.Refs}
	for _, hit := range rd.ScanExtra {
		proof.Named = append(proof.Named, hit.Ref)
	}
	return proof
}
