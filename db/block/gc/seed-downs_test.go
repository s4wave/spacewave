package block_gc

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// upkeepCountingStore counts the transactions that hold the writer while they
// read and the ones that take it only to commit.
type upkeepCountingStore struct {
	*heldTestStore
	held, upkeep int
}

// Update counts a transaction that holds the writer.
func (s *upkeepCountingStore) Update(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	s.held++
	return s.heldTestStore.Update(ctx, fn)
}

// UpdateUpkeep counts a transaction that takes the writer to commit.
func (s *upkeepCountingStore) UpdateUpkeep(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
	s.upkeep++
	return s.heldTestStore.Update(ctx, fn)
}

// TestSeedDownsPushesOwedOnce checks that seeding the down pages pushes every
// block the walk owes a decode, once however many pages name it, leaves the
// proved ones, and never reads while holding the writer.
func TestSeedDownsPushesOwedOnce(t *testing.T) {
	// Name three kinds of block on many small pages: proved, listed but not
	// proved, and without a list.
	const pages, blocks = 1000, 30
	ctx, st := t.Context(), &upkeepCountingStore{heldTestStore: newHeldTestStore()}
	refs, keys := make([]*block.BlockRef, blocks), make([][]byte, blocks)
	for i := range keys {
		sum := sha256.Sum256(binary.BigEndian.AppendUint64(nil, uint64(i)))
		refs[i] = block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, sum[:]))
		keys[i] = BlockKey(refs[i])
	}
	owed := func(i int) bool { return i%3 != 0 }
	err := st.heldTestStore.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		for i := range pages {
			if err := rec.appendLogs(ctx, state, time.Now(), nil, [][]byte{keys[i%blocks], keys[(i+1)%blocks]}); err != nil {
				return err
			}
		}
		for i := range blocks {
			switch i % 3 {
			case 0:
				if err := rec.PutChildren(ctx, refs[i], nil); err != nil {
					return err
				}
			case 1:
				// A list without the mark is one no content proved.
				if err := rec.tx.Set(ctx, rec.key(kindChildren, keys[i]), nil); err != nil {
					return err
				}
			}
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed to the end.
	col, res := NewCollector(st, CollectorOptions{Grace: time.Hour}), &CollectResult{}
	if more, err := col.seed(ctx, nil, res); err != nil || more {
		t.Fatalf("seed: more %v, err %v", more, err)
	}
	if st.held != 0 || st.upkeep == 0 {
		t.Fatalf("seeding held the writer for %d of %d transactions", st.held, st.held+st.upkeep)
	}

	// The front holds exactly the owed blocks. Each slice pushes a block at
	// most once.
	err = st.View(ctx, func(rec *Records) error {
		for i, key := range keys {
			fronted, err := rec.tx.Exists(ctx, rec.key(kindFront, key))
			if err != nil {
				return err
			}
			if fronted != owed(i) {
				t.Errorf("block %d of kind %d on the front: %v", i, i%3, fronted)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(st.upkeep) * blocks * 2 / 3; res.Seeded == 0 || res.Seeded > want { //nolint:gosec // small test count.
		t.Errorf("seeded %d, want at most %d", res.Seeded, want)
	}
}

// TestReadDownKeysStopsAtBudget checks that a seeding slice reads whole down
// pages up to its key budget, and one page past it only when that is the
// first, so no slice grows with the size of the down log.
func TestReadDownKeysStopsAtBudget(t *testing.T) {
	// Log pages of 10 distinct keys each.
	const pages, pageKeys = 20, 10
	ctx, st := t.Context(), newHeldTestStore()
	err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{}
		for i := range pages {
			keys := make([][]byte, pageKeys)
			for j := range keys {
				sum := sha256.Sum256([]byte{byte(i), byte(j)})
				keys[j] = BlockKey(block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA256, sum[:])))
			}
			if err := rec.appendLogs(ctx, state, time.Now(), nil, keys); err != nil {
				return err
			}
		}
		return rec.SetState(ctx, state)
	})
	if err != nil {
		t.Fatal(err)
	}

	// Read a slice at each budget.
	for budget, want := range map[int]int{1: 1, pageKeys: 1, 35: 3, pages * pageKeys: pages, 1000: pages} {
		var page keyPage
		if err := st.View(ctx, func(rec *Records) error { return readDownKeys(ctx, rec, &page, 0, budget) }); err != nil {
			t.Fatal(err)
		}
		if len(page.ends) != want*pageKeys || page.full != (want < pages) {
			t.Errorf("budget %d read %d keys, full %v, want %d pages", budget, len(page.ends), page.full, want)
		}
	}
}
