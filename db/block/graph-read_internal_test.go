package block

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// graphFakeStore serves graph blocks and records what a graph reader asked: the
// single block read width each batch carried and the most refs of a batch. It
// reads a batch in one call, as a store with range reads does.
type graphFakeStore struct {
	StoreOps

	mu sync.Mutex
	// blocks holds each block by ref.
	blocks map[string]*StoredBlock
	// each lists eachReads of the context of each batch.
	each []int
	// widest is the most refs of one batch.
	widest int
	// puts counts the blocks written.
	puts int
}

// newGraphFakeStore returns an empty graphFakeStore.
func newGraphFakeStore() *graphFakeStore {
	return &graphFakeStore{blocks: make(map[string]*StoredBlock)}
}

// add stores a block of size bytes named name, with refs, and returns its ref.
func (s *graphFakeStore) add(t *testing.T, name string, size int, refs ...*BlockRef) *BlockRef {
	t.Helper()

	// Name the block's bytes and hash them into its ref.
	data := make([]byte, size)
	copy(data, name)
	ref, err := BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Store it with its refs.
	s.blocks[ref.MarshalString()] = &StoredBlock{Data: data, Refs: refs, RefsSource: RefsAsserted}
	return ref
}

// GetStoredBlockBatch answers each ref from blocks.
func (s *graphFakeStore) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	// Record the batch's single read width and size.
	s.mu.Lock()
	s.each = append(s.each, eachReads(ctx))
	s.widest = max(s.widest, len(refs))
	s.mu.Unlock()

	// Answer each ref.
	for i, ref := range refs {
		if err := fn(i, s.blocks[ref.MarshalString()], nil); err != nil {
			return err
		}
	}
	return nil
}

// PutBlockBatch counts the written blocks.
func (s *graphFakeStore) PutBlockBatch(_ context.Context, entries []*PutBatchEntry) ([]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts += len(entries)
	return make([]bool, len(entries)), nil
}

// drain receives every result of the batches in flight.
func drainGraphReader(r *graphReader[*BlockRef]) []graphRead[*BlockRef] {
	var out []graphRead[*BlockRef]
	for {
		res, ok := r.next()
		if !ok {
			return out
		}
		out = append(out, res)
	}
}

// leafRefs adds n leaves of size bytes named by prefix and returns their refs.
func (s *graphFakeStore) leafRefs(t *testing.T, prefix string, n, size int) []*BlockRef {
	refs := make([]*BlockRef, n)
	for i := range refs {
		refs[i] = s.add(t, fmt.Sprintf("%s leaf %d", prefix, i), size)
	}
	return refs
}

// TestGraphReaderFillPausesAtBudgetAndResumesOnRelease checks that fill starts
// no batch while the held bytes are at the budget and a batch is in flight,
// and starts batches again once the walk releases the blocks.
func TestGraphReaderFillPausesAtBudgetAndResumesOnRelease(t *testing.T) {
	// Queue 100 blocks of 1000 bytes and read the first four, one block each
	// until the size is known, which holds 4000 bytes over the 2500 budget.
	src := newGraphFakeStore()
	queue := src.leafRefs(t, "a", 100, 1000)
	r := newGraphReader(StoreOps(src), 0, 2500, func(ref *BlockRef) *BlockRef { return ref })
	queue = r.fill(t.Context(), queue)
	if r.batches != graphBatchReads {
		t.Fatalf("%d batches started, want %d to learn the block size", r.batches, graphBatchReads)
	}
	reads := drainGraphReader(r)
	var held int64
	for _, res := range reads {
		held += res.held
	}
	if held != 4000 || r.held.Load() != 4000 {
		t.Fatalf("held %d and counted %d bytes, want 4000", held, r.held.Load())
	}

	// Another fill starts one batch alone, for progress, and no more while it
	// is in flight and the held bytes are over the budget.
	queue = r.fill(t.Context(), queue)
	if r.batches != 1 {
		t.Fatalf("%d batches in flight over the budget, want 1", r.batches)
	}
	reads = append(reads, drainGraphReader(r)...)
	queue = r.fill(t.Context(), queue)
	if r.batches != 1 {
		t.Fatalf("%d batches in flight over the budget, want 1", r.batches)
	}
	reads = append(reads, drainGraphReader(r)...)

	// Release everything the walk held: fill starts batches again, as many
	// as the budget reserves room for.
	for _, res := range reads {
		r.release(res.held)
	}
	if r.held.Load() != 0 {
		t.Fatalf("%d bytes held after releasing every block", r.held.Load())
	}
	r.fill(t.Context(), queue)
	if r.batches < 2 || r.batches > graphBatchReads {
		t.Fatalf("%d batches after the release, want 2 to %d, up to the budget's reservation", r.batches, graphBatchReads)
	}
	drainGraphReader(r)
}

// TestGraphReaderReadsBlockLargerThanBudget checks that a block larger than
// the budget never stops the walk: a batch starts whenever none is in flight.
func TestGraphReaderReadsBlockLargerThanBudget(t *testing.T) {
	// Queue blocks of 1 MiB under a budget of 10 bytes.
	src := newGraphFakeStore()
	queue := src.leafRefs(t, "a", 5, 1<<20)
	r := newGraphReader(StoreOps(src), 0, 10, func(ref *BlockRef) *BlockRef { return ref })

	// Read one at a time, holding every block, which never deadlocks.
	var got int
	for len(queue) != 0 || r.batches != 0 {
		queue = r.fill(t.Context(), queue)
		if r.batches == 0 {
			t.Fatalf("fill stalled with %d blocks queued and %d bytes held", len(queue), r.held.Load())
		}
		for _, res := range drainGraphReader(r) {
			if res.err != nil {
				t.Fatal(res.err)
			}
			if !res.end {
				got++
			}
		}
	}
	if got != 5 || r.held.Load() != 5<<20 {
		t.Fatalf("read %d blocks holding %d bytes, want 5 and %d", got, r.held.Load(), 5<<20)
	}
}

// TestGraphReaderCapsEachReads checks that the single block reads of a batch
// stay at the reads' share of one batch slot, whatever the batch size.
func TestGraphReaderCapsEachReads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads int
		// wantEach is the cap every batch carries, and wantWidest the widest
		// batch the reader starts.
		wantEach, wantWidest int
	}{
		{"default reads", 0, DefaultGraphCopyReads / graphBatchReads, graphBatchBlocks},
		{"wider reads", 2048, 2048 / graphBatchReads, graphBatchBlocks},
		{"narrow reads", 8, 2, 2},
		{"one read", 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Read 6000 small blocks through the reader, releasing each.
			src := newGraphFakeStore()
			queue := src.leafRefs(t, "a", 6000, 8)
			r := newGraphReader(StoreOps(src), tc.reads, 0, func(ref *BlockRef) *BlockRef { return ref })
			for len(queue) != 0 || r.batches != 0 {
				queue = r.fill(t.Context(), queue)
				for _, res := range drainGraphReader(r) {
					r.release(res.held)
				}
			}

			// A batch never asks a store for more single reads than its share.
			if src.widest != tc.wantWidest {
				t.Fatalf("widest batch %d refs, want %d", src.widest, tc.wantWidest)
			}
			for _, each := range src.each {
				if each > tc.wantEach {
					t.Fatalf("a batch of %d refs kept %d single reads in flight, want at most %d", src.widest, each, tc.wantEach)
				}
			}
			if tc.reads == 0 && src.each[len(src.each)-1] != 128 {
				t.Fatalf("a full batch caps single reads at %d, want 128", src.each[len(src.each)-1])
			}
		})
	}
}

// TestCopyGraphReleasesHeldBytes copies trees of blocks larger than the byte
// budget and checks that the copy finishes, and holds no bytes once it has
// written every block, with and without Forget, with a linked block and with a
// hole Missing accepts.
func TestCopyGraphReleasesHeldBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts GraphCopyOptions
		// linked and hole add a linked block and a missing block.
		linked, hole bool
	}{
		{name: "plain"},
		{name: "forget", opts: GraphCopyOptions{Forget: true}},
		{name: "linked", opts: GraphCopyOptions{CountLinked: true}, linked: true},
		{name: "hole", opts: GraphCopyOptions{Missing: func(context.Context, *BlockRef) error { return nil }}, hole: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Build a root over 6 inner blocks of 3 leaves each, every block
			// 64 KiB under a budget of 1 KiB.
			src := newGraphFakeStore()
			var inner []*BlockRef
			for i := range 6 {
				inner = append(inner, src.add(t, fmt.Sprintf("inner %d", i), 64<<10, src.leafRefs(t, fmt.Sprintf("i%d", i), 3, 64<<10)...))
			}
			if tc.linked {
				ref := src.add(t, "linked", 0)
				src.blocks[ref.MarshalString()].Linked = true
				inner = append(inner, ref)
			}
			if tc.hole {
				ref := src.add(t, "hole", 8)
				delete(src.blocks, ref.MarshalString())
				inner = append(inner, ref)
			}
			root := src.add(t, "root", 64<<10, inner...)

			// Copy the graph, bounding the wait for a stalled copy.
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			opts := tc.opts
			opts.MaxHeldBytes = 1 << 10
			c := &graphCopy{src: src, dst: src, opts: &opts, nodes: make(map[string]*graphCopyNode)}
			if err := c.run(ctx, root); err != nil {
				t.Fatalf("copy: %v", err)
			}

			// Every block is written and none is held.
			if tc.hole || tc.linked {
				if c.reader.held.Load() != 0 {
					t.Fatalf("%d bytes held after the copy", c.reader.held.Load())
				}
				return
			}
			if src.puts != 1+6+18 || c.reader.held.Load() != 0 {
				t.Fatalf("copy wrote %d blocks and holds %d bytes, want 25 and 0", src.puts, c.reader.held.Load())
			}
		})
	}
}
