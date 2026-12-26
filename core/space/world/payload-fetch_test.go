package space_world

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
	"github.com/s4wave/spacewave/db/world"
)

// peerServed is a bucket whose copies read a peer for a block it lacks.
type peerServed struct {
	block.StoreOps
	block.LeasedRoots
	block.RootProofs
	// peer serves the blocks the bucket lacks.
	peer *peerBlocks
}

// GetCopySource returns the bucket, then the peer.
func (s *peerServed) GetCopySource() block.StoreOps {
	return block_store.NewStoreReadThrough(
		func() block.StoreOps { return s.StoreOps },
		func() block.StoreOps { return s.peer },
		nil,
	)
}

// peerBlocks is a peer that serves entries.
type peerBlocks struct {
	block.NopStoreOps
	// entries are the blocks the peer serves.
	entries []*block.PutBatchEntry
	// refs says how the peer reports their refs.
	refs block.RefsSource
}

// GetStoredBlock serves ref, or reports that no peer serves it.
func (p *peerBlocks) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	for _, e := range p.entries {
		if e.Ref.EqualsRef(ref) {
			return &block.StoredBlock{Data: e.Data, Refs: e.Refs, RefsSource: p.refs}, nil
		}
	}
	return nil, &block.UnavailableError{Ref: ref, Cause: errors.New("no peer serves it")}
}

// TestRefusedWriteFetchesPayload writes, on a Volume that frees, an object that
// names a block of another device's operation the Volume lacks, as a Cluster
// claims a Task whose input replay never read. The write is refused while the
// block is absent. When a peer serves the block's whole tree, the refusal
// fetches it, and the next try lands and keeps the tree stored through a
// collection. When the peer lacks a block below it, the fetch stores nothing
// that names the missing block: the write stays refused and nothing is owed to
// the settle front.
func TestRefusedWriteFetchesPayload(t *testing.T) {
	for _, tc := range []struct {
		name string
		// refs says how the peer reports refs. A real one only lists them.
		refs block.RefsSource
		// holed has the peer lack the block's child.
		holed bool
	}{
		{name: "asserted", refs: block.RefsAsserted},
		{name: "listed", refs: block.RefsListed},
		{name: "holed", refs: block.RefsListed, holed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Encode the other device's input and the child it names.
			ctx := t.Context()
			entry := func(data string, refs ...*block.BlockRef) *block.PutBatchEntry {
				t.Helper()
				ref, err := block.BuildBlockRef([]byte(data), nil)
				if err != nil {
					t.Fatal(err)
				}
				return &block.PutBatchEntry{Ref: ref, Data: []byte(data), Refs: refs, RefsKnown: true}
			}
			child := entry("child")
			input := entry("input", child.Ref)

			// Open an adapter whose copies reach the peer.
			peer := &peerBlocks{entries: []*block.PutBatchEntry{input, child}, refs: tc.refs}
			if tc.holed {
				peer.entries = peer.entries[:1]
			}
			a, vol := openVolumeAdapter(t, 1<<20, &volume_kvtxinmem.Config{
				VolumeConfig: &volume_controller.Config{GcIntervalDur: "1h"},
				StoreConfig:  &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: "1ns", StampHeldFormat: true},
			}, func(s block.StoreOps) block.StoreOps {
				return &peerServed{StoreOps: s, LeasedRoots: s.(block.LeasedRoots), RootProofs: s.(block.RootProofs), peer: peer}
			})

			// Hold the input as Hold does for the other device's operation.
			if err := a.addPayloads(ctx, []*block.BlockRef{input.Ref}, false); err != nil {
				t.Fatal(err)
			}

			// Write a Task that names it, twice, letting the fetch the
			// refusal started end in between.
			task := entry("claimed Task", input.Ref)
			write := func() error {
				adm := a.newAdmission(world.Candidate{Entries: []*block.PutBatchEntry{task}}, nil, []*block.BlockRef{task.Ref}, nil)
				if err := a.keepAdmitted(ctx, adm); err != nil {
					return err
				}
				return a.landQueued(ctx, adm)
			}
			if err := write(); !errors.Is(err, block.ErrRootNotHeld) {
				t.Fatalf("write of an absent input = %v, want ErrRootNotHeld", err)
			}
			a.waitBackground()
			err := write()
			a.waitBackground()
			if tc.holed != errors.Is(err, block.ErrRootNotHeld) || (!tc.holed && err != nil) {
				t.Fatalf("write after the fetch = %v, holed %v", err, tc.holed)
			}

			// Collect, then check what is stored and that nothing is owed.
			for range 8 {
				time.Sleep(time.Millisecond)
				if _, err := vol.Collect(ctx); err != nil {
					t.Fatal(err)
				}
			}
			stored, err := a.pages.StoreOps.GetBlockExistsBatch(ctx, []*block.BlockRef{input.Ref, child.Ref, task.Ref})
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(stored, tc.holed) {
				t.Fatalf("input, child and Task stored = %v, holed %v", stored, tc.holed)
			}
			res, err := vol.Audit(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.OwedRefs) != 0 {
				t.Fatalf("the settle front is owed %v", res.OwedRefs)
			}
		})
	}
}
