package block_gc

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// Children holds a block's decoded child list split into All, Walk, and Held.
// All is the sorted union of Walk and Held. On a format 12 store, or on a list
// without listMarkHeld, Held is nil and Walk equals All.
type Children struct {
	// All are every child the list holds for liveness.
	All []*block.BlockRef
	// Walk are the children a single-bucket walker follows (All \ Held).
	Walk []*block.BlockRef
	// Held are the held-only children recorded in kindHeld (All ∩ kindHeld).
	Held []*block.BlockRef
}

// GetEdges returns the decoded child list of ref split into All, Walk, and
// Held, and whether the list exists. When the list carries listMarkHeld, it
// reads kindHeld and intersects it with the list so a stale sidecar never
// invents a child.
func (r *Records) GetEdges(ctx context.Context, ref *block.BlockRef) (Children, bool, error) {
	// Read the child list record.
	key := BlockKey(ref)
	val, found, err := r.tx.Get(ctx, r.key(kindChildren, key))
	if err != nil || !found {
		return Children{}, false, err
	}

	// Decode the union list.
	all, err := DecodeChildren(val)
	if err != nil {
		return Children{}, false, err
	}
	if !listHasHeldMark(val) {
		return Children{All: all, Walk: all}, true, nil
	}

	// Read the held-only sidecar and split All into Walk and Held.
	heldVal, heldFound, err := r.tx.Get(ctx, r.key(kindHeld, key))
	if err != nil {
		return Children{}, false, err
	}
	if !heldFound || len(heldVal) == 0 {
		return Children{All: all, Walk: all}, true, nil
	}
	heldKeys, err := decodePackedKeys(heldVal)
	if err != nil {
		return Children{}, false, err
	}
	return splitChildren(all, heldKeys), true, nil
}

// PutEdges writes the child list of ref from its content, recording held-only
// edges (held \ walk) in kindHeld with listMarkHeld on format 13 stores. On
// format 12 stores, or when no held-only edge remains, it writes listMark.
func (r *Records) PutEdges(ctx context.Context, ref *block.BlockRef, walk, held []*block.BlockRef) error {
	// Normalize walk and union sets.
	key := BlockKey(ref)
	if !r.heldFormat || len(held) == 0 {
		if r.heldFormat {
			if err := r.tx.Delete(ctx, r.key(kindHeld, key)); err != nil {
				return err
			}
		}
		return r.tx.Set(ctx, r.key(kindChildren, key), packChildren(listMark, normalizeChildren(walk)))
	}

	// Compute heldOnly = held \ walk and write plain listMark if none remain.
	walkPacked := EncodeChildren(walk)
	heldPacked := EncodeChildren(held)
	heldOnlyPacked, err := subtractChildren(heldPacked, walkPacked)
	if err != nil {
		return err
	}
	if len(heldOnlyPacked) == 0 {
		if err := r.tx.Delete(ctx, r.key(kindHeld, key)); err != nil {
			return err
		}
		return r.tx.Set(ctx, r.key(kindChildren, key), append(bytes.Clone(listMark), walkPacked...))
	}

	// Write the held-only sidecar and union list with listMarkHeld.
	unionPacked, err := unionChildren(walkPacked, heldOnlyPacked)
	if err != nil {
		return err
	}
	if err := r.tx.Set(ctx, r.key(kindHeld, key), heldOnlyPacked); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindChildren, key), append(bytes.Clone(listMarkHeld), unionPacked...))
}

// deleteChildrenAndHeld deletes kindChildren for key and, on format 13 stores,
// its kindHeld sidecar in the same transaction.
func (r *Records) deleteChildrenAndHeld(ctx context.Context, key []byte) error {
	if err := r.tx.Delete(ctx, r.key(kindChildren, key)); err != nil {
		return err
	}
	if r.heldFormat {
		return r.tx.Delete(ctx, r.key(kindHeld, key))
	}
	return nil
}

// decodePackedKeys parses a packed sequence of distinct sorted block keys.
func decodePackedKeys(packed []byte) (map[string]struct{}, error) {
	out := make(map[string]struct{})
	for len(packed) != 0 {
		k, ok := nextBlockKey(packed)
		if !ok {
			return nil, errBadBlockKey
		}
		out[string(k)] = struct{}{}
		packed = packed[len(k):]
	}
	return out, nil
}

// splitChildren partitions all into Walk and Held using heldKeys, intersecting
// heldKeys with all so a stale sidecar never invents a child.
func splitChildren(all []*block.BlockRef, heldKeys map[string]struct{}) Children {
	var walk, held []*block.BlockRef
	for _, ref := range all {
		if _, isHeld := heldKeys[string(BlockKey(ref))]; isHeld {
			held = append(held, ref)
		} else {
			walk = append(walk, ref)
		}
	}
	return Children{All: all, Walk: walk, Held: held}
}

// subtractChildren returns the packed sorted block keys in a that are not in
// b. Both inputs must be sorted, distinct packed block keys.
func subtractChildren(a, b []byte) ([]byte, error) {
	var out []byte
	for len(a) != 0 {
		ka, ok := nextBlockKey(a)
		if !ok {
			return nil, errBadBlockKey
		}
		for len(b) != 0 {
			kb, ok := nextBlockKey(b)
			if !ok {
				return nil, errBadBlockKey
			}
			cmp := bytes.Compare(kb, ka)
			if cmp < 0 {
				b = b[len(kb):]
				continue
			}
			if cmp == 0 {
				b = b[len(kb):]
				ka = nil
			}
			break
		}
		if ka != nil {
			out = append(out, ka...)
		}
		a = a[len(nextKeyOrPanic(a)):]
	}
	return out, nil
}

// nextKeyOrPanic returns the next block key from b after nextBlockKey already
// succeeded on the same slice head.
func nextKeyOrPanic(b []byte) []byte {
	k, _ := nextBlockKey(b)
	return k
}
