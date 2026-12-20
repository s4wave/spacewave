package block_gc

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// ErrListsDropped is returned by an adoption and by turning frees on for a
// Volume whose state records ListsDropped: its child lists and counts no
// longer describe its blocks, so no count it holds may prove a block free.
var ErrListsDropped = errors.New("the volume dropped its child lists; it collects nothing until a recount rebuilds them")

// MarkListsDropped records ListsDropped in the Volume's state, and returns the
// state it leaves. The same write turns frees off and returns the Volume to
// unadopted, ending any adoption or release in progress, so the collector
// nets and frees nothing from then on: it frees only an adopted Volume, and
// SetFrees and an adoption refuse a Volume that dropped its lists. A Volume
// that already records it writes nothing.
//
// Cost: the state record, one point read and at most one write.
func MarkListsDropped(ctx context.Context, store Store) (*LivenessState, error) {
	var state *LivenessState
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Read the state. A Volume that already dropped its lists writes
		// nothing.
		var err error
		state, err = rec.GetState(ctx)
		if err != nil || state.GetListsDropped() {
			return err
		}

		// Record the drop, with frees off and the Volume unadopted.
		state.ListsDropped = true
		state.Frees = false
		state.Adoption = Adoption_ADOPTION_UNADOPTED
		state.AdoptionRun = ""
		state.AdoptCursor = nil
		state.Release = nil
		return rec.SetState(ctx, state)
	})
	return state, err
}

// LandListless stores entries and moves the roots of each bucket in moves in
// one write transaction on a Volume that keeps no child lists, as the store
// Config's skip_child_lists describes. It writes the entries' bytes, evicts
// the tombstones' bytes with their proofs, and writes or frees the root
// entries with their lease index records, and nothing else: no child list,
// count, log, hole, park or state record. It returns, for each entry, whether
// blocks held its bytes before.
//
// Invariant: LandListless runs only on a Volume whose state records
// ListsDropped, and refuses any other, so no collector reads the lists and
// counts it leaves incomplete: such a Volume stays unadopted with frees off,
// as MarkListsDropped describes. It checks roots as Land does with HeldOff: a
// root moves only from the block its writer names as Previous, onto a block
// the batch stores or the store holds, or, attested, onto one the layer
// below holds once the move's attest gate settled, and a leased root only
// onto a live lease.
//
// Cost per call: the state record, one point read; per root, its entry, and
// per distinct lease the roots name, its record; one batched block write; per
// root onto a block outside the batch, its list read and, for an unlisted
// block, one block existence read; per
// tombstone, its proof delete; per moved root, its entry and lease index
// writes. Nothing in it scans.
func LandListless(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	now time.Time,
	entries []*block.PutBatchEntry,
	moves ...BucketRoots,
) ([]bool, error) {
	// Require a Volume that dropped its lists.
	state, err := rec.GetState(ctx)
	if err != nil {
		return nil, err
	}
	if !state.GetListsDropped() {
		return nil, errors.New("listless land on a volume that keeps its child lists")
	}
	l := &lander{rec: rec, blocks: blocks, state: state, now: now.UnixMilli()}

	// Check every root and read each move's attest gate before writing
	// anything.
	held := make([][]*block.BlockRef, len(moves))
	attested := make([][]bool, len(moves))
	attestable := make([]bool, len(moves))
	for i, move := range moves {
		if held[i], attested[i], err = l.checkRoots(ctx, move.BucketID, move.Roots); err != nil {
			return nil, err
		}
		if attestable[i], err = readAttestGate(ctx, move); err != nil {
			return nil, err
		}
	}

	// Check each put and fill an empty ref from its data, noting the blocks
	// the batch stores.
	stores := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry == nil || entry.Tombstone {
			continue
		}
		if len(entry.Data) == 0 {
			return nil, block.ErrEmptyBlock
		}
		if entry.Ref.GetEmpty() {
			ref, err := block.BuildBlockRef(entry.Data, &block.PutOpts{HashType: blocks.GetHashType()})
			if err != nil {
				return nil, err
			}
			entry.Ref = ref
		}
		stores[string(BlockKey(entry.Ref))] = struct{}{}
	}

	// Store the bytes and evict the tombstones' bytes, dropping their
	// proofs.
	existed, err := blocks.PutBlockBatch(ctx, entries)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry != nil && entry.Tombstone {
			if err := rec.DeleteProof(ctx, entry.Ref); err != nil {
				return nil, err
			}
		}
	}

	// Move the roots.
	for i, move := range moves {
		for j, root := range move.Roots {
			if err := l.moveRootListless(ctx, move.BucketID, root, held[i][j], attested[i][j], attestable[i], stores); err != nil {
				return nil, err
			}
		}
	}
	return existed, nil
}

// moveRootListless writes or frees the root, as moveRoot does with no
// holder to count: a root that keeps its block keeps its kind, and a root
// onto a block the batch does not store, the records do not list and the
// store lacks lands attested when root and attestable allow it, and is
// refused as missing otherwise.
func (l *lander) moveRootListless(
	ctx context.Context,
	bucketID string,
	root block.NamedRoot,
	held *block.BlockRef,
	wasAttested,
	attestable bool,
	stores map[string]struct{},
) error {
	// Free an emptied name.
	if root.Ref.GetEmpty() {
		return l.rec.DeleteRoot(ctx, bucketID, root.Name)
	}

	// A root that keeps its block only moves its lease, keeping its kind.
	key := BlockKey(root.Ref)
	entry := heldRootEntry(key, root.Lease)
	if SameRef(root.Ref, held) {
		if wasAttested {
			entry.Target = &RootEntry_Attested{Attested: key}
		}
		return l.rec.SetRoot(ctx, bucketID, root.Name, entry)
	}

	// Require the new block stored: by the batch, listed before the drop
	// even if eviction since moved its bytes below, or by the store.
	// Otherwise attest it.
	if _, ok := stores[string(key)]; !ok {
		found, err := l.rec.Present(ctx, root.Ref)
		if err == nil && !found {
			found, err = l.blocks.GetBlockExists(ctx, root.Ref)
		}
		if err != nil {
			return err
		}
		switch {
		case !found && root.Attested() && attestable:
			entry.Target = &RootEntry_Attested{Attested: key}
		case !found:
			return errors.Wrapf(block.NotFoundError(root.Ref), "named root %q", root.Name)
		}
	}
	return l.rec.SetRoot(ctx, bucketID, root.Name, entry)
}
