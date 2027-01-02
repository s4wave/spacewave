package kvtx

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestCanceledBatchReadFails checks that a batch read whose context ended
// reports it: a nil error says fn saw every ref, and a caller would take the
// ones it did not see as missing.
func TestCanceledBatchReadFails(t *testing.T) {
	// Name more blocks than one chunk reads.
	v := openWaitVolume(t, "1h")
	refs := make([]*block.BlockRef, 3*storedBlockChunkSize)
	for i := range refs {
		ref, err := block.BuildBlockRef(binary.BigEndian.AppendUint64(nil, uint64(i)), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}

	// Read them with a canceled context.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	seen := 0
	err := v.GetStoredBlockBatch(ctx, refs, func(int, *block.StoredBlock, error) error {
		seen++
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled batch = %v after %d of %d refs, want its cancel", err, seen, len(refs))
	}
}

// TestSplittingCopyBoundsCommits checks that a copy asking which blocks to drop
// commits about migrateBatchBytes at a time, rather than every block one drop
// check holds.
func TestSplittingCopyBoundsCommits(t *testing.T) {
	// Store two and a half commits of blocks, fewer than one drop check.
	const size, count = 1 << 20, 80
	ctx, keys, src := t.Context(), store_kvkey.NewDefaultKVKey(), store_inmem.NewStore()
	tx, err := src.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := range count {
		data := binary.BigEndian.AppendUint64(make([]byte, 0, size), uint64(i))[:size]
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		rm, err := ref.MarshalKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, keys.GetBlockKey(rm), data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Copy them, keeping every block, and measure each commit.
	var last, largest uint64
	opts := SplitOptions{Drop: func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
		return make([]bool, len(refs)), nil
	}}
	err = CopyStoreSplitting(ctx, src, store_inmem.NewStore(), keys, opts, func(p CopyProgress) {
		largest, last = max(largest, p.Bytes-last), p.Bytes
	})
	if err != nil {
		t.Fatal(err)
	}
	if last < size*count {
		t.Fatalf("copied %d bytes, want all %d blocks", last, count)
	}
	if limit := uint64(migrateBatchBytes + 2*size); largest > limit {
		t.Fatalf("largest commit = %d bytes, want at most %d", largest, limit)
	}
}
