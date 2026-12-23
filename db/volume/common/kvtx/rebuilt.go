package kvtx

import (
	"context"
	"strconv"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
)

// RebuiltRootBucket is the bucket whose named roots hold what a store was
// rebuilt from, one per root, named by their position.
const RebuiltRootBucket = "rebuilt-store"

// ErrRebuiltStoreOwned is returned for a store that a Volume has used, which a
// tool may no longer write under it.
var ErrRebuiltStoreOwned = errors.New("a Volume has used the store")

// CheckRebuilding returns nil while the store rec reads is still a tool's to
// write: it holds no named root but those of StampRebuiltStore, and no adoption
// or frees ever ran on it. A list written past that would leave its children's
// counts short, and a collector could free them.
func CheckRebuilding(ctx context.Context, rec *block_gc.Records) error {
	// Refuse any trace of a collector.
	state, err := rec.GetState(ctx)
	if err != nil {
		return err
	}
	if state.GetListsDropped() {
		return block_gc.ErrListsDropped
	}
	if state.GetAdoption() != block_gc.Adoption_ADOPTION_UNADOPTED || state.GetAdoptionRun() != "" || state.GetAdoptAtUnixMilli() != 0 || state.GetFrees() {
		return ErrRebuiltStoreOwned
	}

	// Refuse another writer's root.
	return rec.ScanRoots(ctx, func(bucketID, _ string, _ *block_gc.RootEntry) error {
		if bucketID != RebuiltRootBucket {
			return ErrRebuiltStoreOwned
		}
		return nil
	})
}

// RebuiltRoots returns the roots StampRebuiltStore recorded in store, none for
// a store it has not stamped.
func RebuiltRoots(ctx context.Context, store kvtx.Store) ([]*block.BlockRef, error) {
	// Open one snapshot.
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Collect the block each root holds.
	var roots []*block.BlockRef
	err = OpenRecords(tx).ListRoots(ctx, RebuiltRootBucket, "", func(_ string, entry *block_gc.RootEntry) error {
		ref, _, err := block_gc.ParseBlockKey(entry.GetHeld())
		roots = append(roots, ref)
		return err
	})
	return roots, err
}

// HoldsChildLists reports whether store holds any child list.
func HoldsChildLists(ctx context.Context, store kvtx.Store) (bool, error) {
	// Open one snapshot.
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()

	// Stop at the first list.
	found := errors.New("found")
	err = OpenRecords(tx).ScanChildren(ctx, func(*block.BlockRef, []*block.BlockRef) error { return found })
	if errors.Is(err, found) {
		return true, nil
	}
	return false, err
}

// StampRebuiltStore makes store, whose child lists a tool wrote from outside a
// Volume, one a Volume opens at the current format. It names roots under
// RebuiltRootBucket and records the store unadopted with its generation Open,
// in one commit, so the first adoption counts every holder before any free.
//
// Invariant: until an owner releases them through a Volume, the roots hold what
// the store was rebuilt from, whatever other roots the owner has yet to write.
//
// A later rebuild from newer roots may stamp the store again, which replaces
// the roots. It refuses a store CheckRebuilding refuses, one of another format,
// and a root without a child list, which the store does not hold. also, nil for
// nothing, writes the rest of what the owner needs in the same commit.
func StampRebuiltStore(ctx context.Context, store kvtx.Store, roots []*block.BlockRef, also func(tx kvtx.TxOps) error) error {
	// Hold the writer from the checks to the commit.
	if len(roots) == 0 {
		return errors.New("a rebuilt store needs a root")
	}
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Refuse a store of another format.
	keys := store_kvkey.NewDefaultKVKey()
	data, stamped, err := tx.Get(ctx, keys.GetFormatVersionKey())
	if err != nil {
		return err
	}
	if stamped {
		version, err := store_kvkey.ParseFormatVersion(data)
		if err != nil {
			return err
		}
		if version != store_kvkey.FormatVersion {
			return errors.Errorf("the store has format %d, want %d", version, store_kvkey.FormatVersion)
		}
	}

	// Refuse a store that has an owner.
	rec := OpenRecords(tx)
	if err := CheckRebuilding(ctx, rec); err != nil {
		return err
	}

	// Drop the roots of an earlier rebuild.
	var old []string
	if err := rec.ListRoots(ctx, RebuiltRootBucket, "", func(name string, _ *block_gc.RootEntry) error {
		old = append(old, name)
		return nil
	}); err != nil {
		return err
	}
	for _, name := range old {
		if err := rec.DeleteRoot(ctx, RebuiltRootBucket, name); err != nil {
			return err
		}
	}

	// Name the roots.
	for i, ref := range roots {
		held, err := rec.HasChildren(ctx, ref)
		if err != nil {
			return err
		}
		if !held {
			return errors.Errorf("the store holds no child list for root %s", ref.MarshalString())
		}
		entry := &block_gc.RootEntry{Target: &block_gc.RootEntry_Held{Held: block_gc.BlockKey(ref)}}
		if err := rec.SetRoot(ctx, RebuiltRootBucket, strconv.Itoa(i), entry); err != nil {
			return err
		}
	}

	// Write what goes with them.
	if also != nil {
		if err := also(tx); err != nil {
			return err
		}
	}

	// Record a new store's state and format.
	if !stamped {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		state.Generation = block_gc.Generation_GENERATION_OPEN
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := tx.Set(ctx, keys.GetFormatVersionKey(), store_kvkey.MarshalFormatVersion(store_kvkey.FormatVersion)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
