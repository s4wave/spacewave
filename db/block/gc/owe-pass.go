package block_gc

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// OwePassResult reports what one or more slices of the format 13 owe pass did.
type OwePassResult struct {
	// Lists counts child lists walked.
	Lists uint64
	// Pushed counts absent, stored-unlisted, or unverified walk children
	// pushed onto the front.
	Pushed uint64
	// HoleNamers counts hole namer entries written for pre-stamp lists.
	HoleNamers uint64
	// Done reports whether HeldUpgrade.Done is now true.
	Done bool
}

// OwePassSlice advances the format 13 background owe pass by at most
// sliceRecords lists in one transaction. While Sweeping it waits without
// advancing. While Settled it reopens once at the first child to owe.
func OwePassSlice(ctx context.Context, store Store) (OwePassResult, error) {
	var res OwePassResult
	err := store.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
		// Skip format 12 stores, completed upgrades, and Sweeping generations.
		if !rec.HeldFormat() {
			res.Done = true
			return nil
		}
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		upg := state.GetHeldUpgrade()
		if upg != nil && upg.GetDone() {
			res.Done = true
			return nil
		}
		gen := state.GetGeneration()
		if gen == Generation_GENERATION_SWEEPING {
			return nil
		}
		upg = cloneHeldUpgrade(upg, gen)

		// Read up to sliceRecords child lists after the cursor.
		type listEntry struct {
			key []byte
			val []byte
		}
		var lists []listEntry
		err = rec.scan(ctx, rec.key(kindChildren), upg.GetCursor(), func(key []byte, value func() ([]byte, error)) (bool, error) {
			v, err := value()
			if err != nil {
				return false, err
			}
			lists = append(lists, listEntry{key: bytes.Clone(key), val: bytes.Clone(v)})
			return len(lists) < sliceRecords, nil
		})
		if err != nil {
			return err
		}

		// Process each list: push absent, stored-unlisted, or unverified
		// children and record hole namers for open holes.
		for _, entry := range lists {
			res.Lists++
			gen, err = oweListEntry(ctx, rec, blocks, state, upg, gen, entry.key, entry.val, &res)
			if err != nil {
				return err
			}
		}

		// Advance the cursor strictly past the last processed key, or mark Done.
		if len(lists) < sliceRecords {
			upg.Cursor = nil
			upg.Child = nil
			upg.Done = true
			res.Done = true
		} else {
			upg.Cursor = append(bytes.Clone(lists[len(lists)-1].key), 0)
		}
		state.HeldUpgrade = upg
		return rec.SetState(ctx, state)
	})
	return res, err
}

// cloneHeldUpgrade copies upg or initializes a fresh HeldUpgrade for gen,
// resetting the cursor if the generation changed before completion.
func cloneHeldUpgrade(upg *HeldUpgrade, gen Generation) *HeldUpgrade {
	if upg == nil || upg.GetGeneration() != gen {
		return &HeldUpgrade{Generation: gen}
	}
	return &HeldUpgrade{
		Cursor:     bytes.Clone(upg.GetCursor()),
		Child:      bytes.Clone(upg.GetChild()),
		Done:       upg.GetDone(),
		Generation: upg.GetGeneration(),
	}
}

// oweListEntry owes unverified, stored-unlisted, or absent children of one
// list and records hole namer entries for open holes.
func oweListEntry(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	state *LivenessState,
	upg *HeldUpgrade,
	gen Generation,
	listKey, listVal []byte,
	res *OwePassResult,
) (Generation, error) {
	// Parse the child keys out of the list value.
	packed := listKeys(listVal)
	var childKeys [][]byte
	for len(packed) != 0 {
		ck, ok := nextBlockKey(packed)
		if !ok {
			return gen, errBadBlockKey
		}
		childKeys = append(childKeys, ck)
		packed = packed[len(ck):]
	}
	if len(childKeys) == 0 {
		return gen, nil
	}

	// Classify all children in one batch and apply owe transitions.
	states, err := rec.readChildStates(ctx, blocks, gen, nil, childKeys)
	if err != nil {
		return gen, err
	}
	for _, ck := range childKeys {
		info := states[string(ck)]
		switch info.state {
		case childHole, childRecovered, childPending:
			if listMarked(listVal) {
				if err := rec.putHoleNamer(ctx, ck, listKey); err != nil {
					return gen, err
				}
				res.HoleNamers++
			}
		case childAbsent, childStoredUnlisted, childUnverified:
			if gen == Generation_GENERATION_SETTLED {
				if err := rec.reopen(ctx, state); err != nil {
					return gen, err
				}
				gen = Generation_GENERATION_OPEN
				upg.Generation = gen
			}
			if err := rec.addFront(ctx, ck); err != nil {
				return gen, err
			}
			if info.state == childAbsent {
				rec.pushedUnborn = true
			}
			if info.state == childStoredUnlisted {
				if err := rec.tx.Set(ctx, rec.key(kindUnmarked, ck), nil); err != nil {
					return gen, err
				}
			}
			res.Pushed++
		}
	}
	return gen, nil
}

// RunOwePass runs OwePassSlice until HeldUpgrade.Done is true or Sweeping
// pauses it.
func RunOwePass(ctx context.Context, store Store) (OwePassResult, error) {
	var total OwePassResult
	for {
		step, err := OwePassSlice(ctx, store)
		total.Lists += step.Lists
		total.Pushed += step.Pushed
		total.HoleNamers += step.HoleNamers
		total.Done = step.Done
		if err != nil || step.Done || step.Lists == 0 {
			return total, err
		}
	}
}
