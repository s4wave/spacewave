package packcopy

import (
	"context"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// Locator reports, for each ref, whether a store holds the block, without
// reading it. PackStore implements it over its local index.
type Locator interface {
	// LocateBlocks returns one answer a ref.
	LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error)
}

// WorldTyper is a typer whose types can be saved and which reads for a batch.
type WorldTyper interface {
	SavingTyper
	BatchTyper
}

// HiddenRefs is a typer that follows what another typer's blocks name without
// reporting it: each of Decoded.Named that one of the stores holds becomes a
// ref without a type. The fetch, the copy and the check of the copy all decode
// through it, so they agree on a block's children whichever type each of them
// reached it by. A hash that is plain data and happens to name a stored block
// keeps that block, which is safe.
type HiddenRefs struct {
	WorldTyper
	// stores are asked in order for each hash.
	stores []Locator
	// named counts the hashes looked up.
	named atomic.Uint64
	// followed counts those a store held.
	followed atomic.Uint64
}

// NewHiddenRefs returns typer with the refs its types hide, as found in stores.
func NewHiddenRefs(typer WorldTyper, stores ...Locator) *HiddenRefs {
	return &HiddenRefs{WorldTyper: typer, stores: stores}
}

// Named returns the hashes looked up so far.
func (h *HiddenRefs) Named() uint64 { return h.named.Load() }

// Followed returns how many of them named a block a store holds.
func (h *HiddenRefs) Followed() uint64 { return h.followed.Load() }

// Decode decodes the block and adds the hidden refs to its refs.
func (h *HiddenRefs) Decode(ctx context.Context, typ any, ref *block.BlockRef, data []byte) (Decoded, bool, error) {
	// Decode the block by its type.
	dec, ok, err := h.WorldTyper.Decode(ctx, typ, ref, data)
	if err != nil || !ok || len(dec.Named) == 0 {
		return dec, ok, err
	}
	h.named.Add(uint64(len(dec.Named)))

	// Follow the hashes that name a stored block.
	held, err := h.LocateBlocks(ctx, dec.Named)
	if err != nil {
		return Decoded{}, false, errors.Wrap(err, "locate hidden refs")
	}
	var plain []*block.BlockRef
	for i, target := range dec.Named {
		if held[i] {
			h.followed.Add(1)
			dec.Refs = append(dec.Refs, TypedRef{Ref: target})
		} else {
			plain = append(plain, target)
		}
	}
	dec.Named = plain
	return dec, true, nil
}

// LocateBlocks reports the blocks any of the stores holds.
func (h *HiddenRefs) LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Ask each store for the blocks no earlier one holds.
	found := make([]bool, len(refs))
	left := make([]int, len(refs))
	for i := range refs {
		left[i] = i
	}
	for _, store := range h.stores {
		if len(left) == 0 {
			break
		}
		ask := make([]*block.BlockRef, len(left))
		for j, i := range left {
			ask[j] = refs[i]
		}
		held, err := store.LocateBlocks(ctx, ask)
		if err != nil {
			return nil, err
		}

		// Keep the ones it lacks for the next store.
		rest := left[:0]
		for j, i := range left {
			if held[j] {
				found[i] = true
			} else {
				rest = append(rest, i)
			}
		}
		left = rest
	}
	return found, nil
}

// _ checks HiddenRefs is as capable as the typer it wraps, and a Locator.
var (
	_ WorldTyper = (*HiddenRefs)(nil)
	_ Locator    = (*HiddenRefs)(nil)
)
