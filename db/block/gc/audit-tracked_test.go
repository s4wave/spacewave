package block_gc

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// trackedAuditStore is a held test store that reports no block bytes, so an
// audit reads every block without a child list as absent.
type trackedAuditStore struct {
	*heldTestStore
}

// BlockStored reports no bytes.
func (trackedAuditStore) BlockStored(context.Context, *block.BlockRef) (bool, error) {
	return false, nil
}

// ScanBlocks reports no stored blocks.
func (trackedAuditStore) ScanBlocks(context.Context, func(refs []*block.BlockRef) error) error {
	return nil
}

// TestAuditListsTrackedAbsentApart verifies that on a format 13 store an
// audit lists an absent child the records track as foreign, peer-held or
// pending under that kind, lists only the untracked one as a hole, and
// records a hole for that one alone.
func TestAuditListsTrackedAbsentApart(t *testing.T) {
	// Build a parent that names four absent children.
	ctx := t.Context()
	st := trackedAuditStore{heldTestStore: newHeldTestStore()}
	names := []string{"tracked-foreign", "tracked-peer", "tracked-pending", "tracked-hole"}
	refs := make([]*block.BlockRef, len(names))
	for i, name := range names {
		ref, err := block.BuildBlockRef([]byte(name), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}
	parent, err := block.BuildBlockRef([]byte("tracked-parent"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Root the parent on an adopted store and track the first three children.
	err = st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state := &LivenessState{
			Adoption:                   Adoption_ADOPTION_ADOPTED,
			AdoptAtUnixMilli:           time.Now().Add(-time.Hour).UnixMilli(),
			Generation:                 Generation_GENERATION_OPEN,
			GenerationVerifierRevision: ListVerifierRevision,
			Frees:                      true,
			OpenEpoch:                  1,
			HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
		}
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if err := rec.PutEdges(ctx, parent, nil, refs); err != nil {
			return err
		}
		if err := rec.SetRoot(ctx, "b", "r", heldRootEntry(BlockKey(parent), "")); err != nil {
			return err
		}
		for i, kind := range []byte{kindForeign, kindPeer, kindPending} {
			if err := rec.tx.Set(ctx, rec.key(kind, BlockKey(refs[i])), nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Audit without recording, then recording, then once more to read the
	// recorded hole back as a hole.
	for i, record := range []bool{false, true, false} {
		res, err := Audit(ctx, st, time.Now(), record)
		if err != nil {
			t.Fatalf("audit %d: %v", i, err)
		}
		for j, got := range [][]*block.BlockRef{res.ForeignRefs, res.PeerRefs, res.PendingRefs, res.HoleRefs} {
			if len(got) != 1 || !got[0].EqualsRef(refs[j]) {
				t.Fatalf("audit %d listed %v under %s, want that child alone", i, got, names[j])
			}
		}
		want := uint64(0)
		if record {
			want = 1
		}
		if res.Holes != want || res.Owed != 0 {
			t.Fatalf("audit %d recorded %d holes with %d owed, want %d and none", i, res.Holes, res.Owed, want)
		}
	}

	// Only the untracked child gained a hole record.
	err = st.View(ctx, func(rec *Records) error {
		for i, ref := range refs {
			hole, err := rec.tx.Exists(ctx, rec.key(kindHole, BlockKey(ref)))
			if err != nil {
				return err
			}
			if hole != (i == 3) {
				t.Fatalf("%s has a hole record: %v", names[i], hole)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
