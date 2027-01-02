package packcopy

import (
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// ReasonUndecodable is a block with unknown refs that its type does not
// decode, so the walk cannot learn its refs.
const ReasonUndecodable = "undecodable"

// Typer decodes blocks by type, so the walk learns the refs of a block whose
// store does not know them. A type is the Typer's own value: the walk only
// carries it from a block to its children.
type Typer interface {
	// RootType returns the type of a root, nil when it has none.
	RootType(ref *block.BlockRef) any
	// Decode decodes data, the verified bytes of ref, as typ, and returns ok
	// false when typ cannot say what the block holds. It is called
	// concurrently.
	Decode(ctx context.Context, typ any, ref *block.BlockRef, data []byte) (dec Decoded, ok bool, err error)
}

// BatchTyper is a Typer that must read other blocks to decode some blocks, such
// as a World's Object, whose root's type is in the World's graph. Prepare reads
// for a batch of them together. A caller holds no batch of the copy's sources
// open around Prepare, or around Decode of a block Waits names, since both read
// through those sources.
type BatchTyper interface {
	Typer
	// Waits reports whether Decode of data as typ reads other blocks.
	Waits(typ any, data []byte) bool
	// Prepare does those reads for blocks. Decode works without it.
	Prepare(ctx context.Context, blocks []TypedData) error
}

// TypedData is a block's bytes with its type.
type TypedData struct {
	// Type is the block's type.
	Type any
	// Data is the block's stored bytes.
	Data []byte
}

// typeBlock decodes stored, the verified block ref, as typ. A block whose store
// lists its refs keeps them, with any its bytes name and the list lacks, since a
// recorded list may lack a child, and without the Git object IDs listed that its
// bytes do not name as refs. It gains the held-only refs decoded from its
// bytes, and its children gain their types. A block whose refs are unknown takes
// the decoded refs, or stays a hole when its type cannot decode it.
func typeBlock(ctx context.Context, typer Typer, typ any, ref *block.BlockRef, stored *block.StoredBlock) (*block.StoredBlock, map[block.RefKey]any, string, error) {
	dec, err := decodeTyped(ctx, typer, typ, ref, stored)
	if err != nil {
		return nil, nil, "", err
	}
	typed, kids, reason := applyDecoded(stored, dec, typer != nil && typ != nil)
	return typed, kids, reason, nil
}

// decodeTyped decodes stored as typ, and returns nil for a block without a type
// or one its type does not decode.
func decodeTyped(ctx context.Context, typer Typer, typ any, ref *block.BlockRef, stored *block.StoredBlock) (*Decoded, error) {
	if typer == nil || typ == nil {
		return nil, nil
	}
	dec, ok, err := typer.Decode(ctx, typ, ref, stored.Data)
	if err != nil || !ok {
		return nil, err
	}
	return &dec, nil
}

// applyDecoded merges what a block's bytes say of its refs, nil when they were
// not decoded, with what its store says, as typeBlock describes. typed is set
// for a block that has a type.
func applyDecoded(stored *block.StoredBlock, dec *Decoded, typed bool) (*block.StoredBlock, map[block.RefKey]any, string) {
	// A block that was not decoded keeps what its store says.
	if dec == nil {
		switch {
		case stored.RefsSource.Recorded():
			return stored, nil, ""
		case typed:
			return nil, nil, ReasonUndecodable
		}
		return nil, nil, ReasonRefsUnknown
	}

	// Type the children.
	kids := make(map[block.RefKey]any, len(dec.Refs))
	for _, t := range dec.Refs {
		if t.Type != nil && !t.Ref.GetEmpty() {
			kids[t.Ref.Key()] = t.Type
		}
	}
	refs := make([]*block.BlockRef, 0, len(dec.Refs))
	for _, t := range dec.Refs {
		if !t.Ref.GetEmpty() {
			refs = append(refs, t.Ref)
		}
	}
	if stored.RefsSource.Recorded() {
		// Add the held refs only the bytes name, which a pack keeps none of,
		// and the refs the list lacks. Drop the Git object IDs it should not
		// have.
		listed := dropGitObjectIDs(stored.Refs, refs)
		lacks := lackedRefs(listed, refs)
		if len(dec.Held) != 0 || len(lacks) != 0 || len(listed) != len(stored.Refs) {
			full := *stored
			if len(dec.Held) != 0 {
				full.HeldRefs = dec.Held
			}
			full.Refs = slices.Concat(listed, lacks)
			stored = &full
		}
		return stored, kids, ""
	}

	// Take the decoded refs in place of the unknown ones.
	return &block.StoredBlock{Data: stored.Data, Refs: refs, HeldRefs: dec.Held, RefsSource: block.RefsAsserted}, kids, ""
}

// dropGitObjectIDs returns the listed refs without the Git object IDs that named,
// the refs decoded from the block's bytes, lacks. An old scan took any SHA-1 hash
// in the bytes for a child. It returns listed itself when it drops none.
func dropGitObjectIDs(listed, named []*block.BlockRef) []*block.BlockRef {
	// Most lists hold none, so look before copying.
	if !slices.ContainsFunc(listed, (*block.BlockRef).IsGitObjectID) {
		return listed
	}

	// Keep every other ref, and each ID the bytes name as a ref.
	refs := make(map[block.RefKey]struct{}, len(named))
	for _, ref := range named {
		refs[ref.Key()] = struct{}{}
	}
	return slices.DeleteFunc(slices.Clone(listed), func(ref *block.BlockRef) bool {
		_, ok := refs[ref.Key()]
		return !ok && ref.IsGitObjectID()
	})
}

// lackedRefs returns the refs of want that have lacks.
func lackedRefs(have, want []*block.BlockRef) []*block.BlockRef {
	// Collect the refs held.
	held := make(map[block.RefKey]struct{}, len(have))
	for _, ref := range have {
		if !ref.GetEmpty() {
			held[ref.Key()] = struct{}{}
		}
	}

	// Take the others, each once.
	var out []*block.BlockRef
	for _, ref := range want {
		if ref.GetEmpty() {
			continue
		}
		key := ref.Key()
		if _, ok := held[key]; !ok {
			held[key] = struct{}{}
			out = append(out, ref)
		}
	}
	return out
}
