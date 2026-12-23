package packcopy

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// hidingTyper is a lineTyper with a type, "blind", that decodes a node and
// reports none of its refs, as a wrong type does.
type hidingTyper struct{ lineTyper }

// Decode decodes the block, naming what the blind type does not report.
func (h hidingTyper) Decode(ctx context.Context, typ any, ref *block.BlockRef, data []byte) (Decoded, bool, error) {
	if typ != "blind" {
		return h.lineTyper.Decode(ctx, typ, ref, data)
	}
	dec, ok, err := h.lineTyper.Decode(ctx, "node", ref, data)
	var out Decoded
	for _, t := range dec.Refs {
		out.Named = append(out.Named, t.Ref)
	}
	return out, ok, err
}

// SaveType saves a type as its name.
func (hidingTyper) SaveType(typ any) ([]byte, error) { return []byte(typ.(string)), nil }

// LoadType loads a type by its name.
func (hidingTyper) LoadType(data []byte) (any, bool, error) { return string(data), true, nil }

// Waits reports that no block's decoding reads others.
func (hidingTyper) Waits(any, []byte) bool { return false }

// Prepare has nothing to read.
func (hidingTyper) Prepare(context.Context, []TypedData) error { return nil }

// LocateBlocks reports the blocks of the map.
func (m mapSource) LocateBlocks(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
	held := make([]bool, len(refs))
	for i, ref := range refs {
		held[i] = m[ref.MarshalString()] != nil
	}
	return held, nil
}

// failingLocator is a store whose index does not answer.
type failingLocator struct{}

// errLocate is the failure it reports.
var errLocate = errors.New("index unreadable")

// LocateBlocks fails.
func (failingLocator) LocateBlocks(context.Context, []*block.BlockRef) ([]bool, error) {
	return nil, errLocate
}

// TestHiddenRefs checks that a child a wrong type hides is copied and listed
// under its parent, that a hash of no stored block is not, and that a check
// through the source's index refuses a copy made without looking.
func TestHiddenRefs(t *testing.T) {
	// Hold a node with one stored child, whose recorded refs are unknown, and
	// one hash that no store holds.
	leaf, digest := newTypedBlock(t, "leaf"), newTypedBlock(t, "digest")
	node := newTypedBlock(t, "node", "leaf", leaf, "leaf", digest)
	source := mapSource{
		leaf.ref.MarshalString(): {Data: leaf.data, RefsSource: block.RefsAsserted},
		node.ref.MarshalString(): {Data: node.data},
	}
	blind := hidingTyper{lineTyper{root: "blind"}}

	// copyWith copies the node by the blind type through typer.
	copyWith := func(typer Typer) (mapSource, kvtx.Store, *Result) {
		t.Helper()
		target := &fakeTarget{blocks: make(mapSource)}
		lists := store_kvtx_inmem.NewStore()
		result, err := Copy(t.Context(), &Options{
			Roots:   []*block.BlockRef{node.ref},
			Target:  target,
			Sources: []Source{source},
			Proofs:  store_kvtx_inmem.NewStore(),
			Typer:   typer,
			Holes:   func(*block.BlockRef, string) error { return nil },
			BeforeWrite: func(ctx context.Context, batch []*block.PutBatchEntry) error {
				return RecordChildLists(ctx, lists, batch)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return target.blocks, lists, result
	}

	// verify checks a copy by the blind type, against the source's index.
	verify := func(target mapSource, lists kvtx.Store) (*VerifyResult, map[string]string) {
		t.Helper()
		faults := make(map[string]string)
		result, err := Verify(t.Context(), &VerifyOptions{
			Roots:  []*block.BlockRef{node.ref},
			Target: target,
			Holder: source,
			Lists:  lists,
			Queue:  store_kvtx_inmem.NewStore(),
			Typer:  NewHiddenRefs(blind, source),
			Fault:  func(ref *block.BlockRef, fault string) { faults[ref.MarshalString()] = fault },
		})
		if err != nil {
			t.Fatal(err)
		}
		return result, faults
	}

	// The copy takes the hidden child. The check finds the copy whole, save that
	// no type vouches for what lies below that child, which someone must accept.
	hidden := NewHiddenRefs(blind, source)
	target, lists, result := copyWith(hidden)
	if !result.Complete || target[leaf.ref.MarshalString()] == nil || len(target[node.ref.MarshalString()].Refs) != 1 {
		t.Fatalf("the copy left the hidden child behind: %+v", result)
	}
	if hidden.Named() != 2 || hidden.Followed() != 1 {
		t.Fatalf("followed %d of %d hashes, want 1 of 2", hidden.Followed(), hidden.Named())
	}
	if checked, faults := verify(target, lists); checked.Faults != 0 || len(checked.Absent) != 0 || len(faults) != 1 || faults[leaf.ref.MarshalString()] != FaultUntyped+FaultLeafSuffix {
		t.Fatalf("a good copy gave %+v, %v", checked, faults)
	}

	// A copy made without looking seems complete, and fails the check.
	target, lists, result = copyWith(blind)
	if !result.Complete {
		t.Fatalf("the blind copy found a hole: %+v", result)
	}
	if checked, faults := verify(target, lists); checked.Good() || faults[leaf.ref.MarshalString()] != ReasonMissing || faults[node.ref.MarshalString()] == "" {
		t.Fatalf("a copy without the hidden child gave %+v, %v", checked, faults)
	}

	// An index that does not answer fails the decoding.
	if _, _, err := NewHiddenRefs(blind, failingLocator{}).Decode(t.Context(), "blind", node.ref, node.data); !errors.Is(err, errLocate) {
		t.Fatalf("an unreadable index gave %v", err)
	}
}

// TestVerifyStranded checks that a held-only ref to a block the source holds
// and the copy lacks is a fault, and one to another store's block is not.
func TestVerifyStranded(t *testing.T) {
	// Give the root a held-only ref.
	here := newTypedBlock(t, "here")
	f := newVerifyFixture(t)
	run := func(source mapSource) *VerifyResult {
		t.Helper()
		result, err := Verify(t.Context(), &VerifyOptions{
			Roots:  []*block.BlockRef{f.root.ref},
			Target: f.target,
			Holder: source,
			Lists:  f.lists,
			Queue:  store_kvtx_inmem.NewStore(),
			Typer:  heldTyper{lineTyper: lineTyper{root: "node"}, holder: f.root.ref, held: []*block.BlockRef{here.ref}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	// Check it against a source without and with the block.
	if result := run(mapSource{}); !result.Good() {
		t.Fatalf("another store's block gave %+v", result)
	}
	if result := run(mapSource{here.ref.MarshalString(): {Data: here.data}}); result.Good() || result.Faults != 1 {
		t.Fatalf("a block left behind gave %+v, want one fault", result)
	}
}

// fakeTarget keeps the blocks of a copy in memory.
type fakeTarget struct {
	// blocks are the blocks written.
	blocks mapSource
}

// GetStoredBlock returns a block written.
func (f *fakeTarget) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return f.blocks.GetStoredBlock(ctx, ref)
}

// LocateBlocks reports the blocks written.
func (f *fakeTarget) LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return f.blocks.LocateBlocks(ctx, refs)
}

// GetBatchLimits returns the size of one pack.
func (f *fakeTarget) GetBatchLimits() block.BatchLimits {
	return block.BatchLimits{Bytes: 1 << 20, Workers: 1}
}

// PutBlockBatch keeps the batch.
func (f *fakeTarget) PutBlockBatch(_ context.Context, batch []*block.PutBatchEntry) ([]bool, error) {
	for _, entry := range batch {
		f.blocks[entry.Ref.MarshalString()] = &block.StoredBlock{Data: entry.Data, Refs: entry.Refs, RefsSource: block.RefsAsserted}
	}
	return make([]bool, len(batch)), nil
}
