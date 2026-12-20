//go:build darwin || linux || windows

package kvtx

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
)

// TestStoreReaderBatchedChunkAndScopedSnapshot verifies batched GetStoredBlockBatch
// reads on file-backed s4db, per-ref corruption isolation, cancellation, and
// pinned snapshot consistency on BeginReadOperation (scopedStoreReader).
func TestStoreReaderBatchedChunkAndScopedSnapshot(t *testing.T) {
	// Open a real file-backed s4db Volume with atomic liveness enabled.
	ctx := t.Context()
	db, err := s4db.Open(filepath.Join(t.TempDir(), "reader.s4wave"), s4db.Options{CacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	kvKey := store_kvkey.NewDefaultKVKey()
	vol, err := NewVolume(ctx, "test/store-reader", kvKey, db, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		t.Fatalf("NewVolume: %v", err)
	}
	defer func() { _ = vol.Close() }()
	if !vol.SupportsConcurrentSnapshots() {
		t.Fatal("s4db-backed Volume should report SupportsConcurrentSnapshots=true")
	}

	// Store a parent block referencing a child block, an unverified block, and a
	// block whose stored bytes will be tampered to test corruption isolation.
	childData := []byte("child-block-payload")
	childRef, _, err := vol.PutBlock(ctx, childData, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatalf("put child: %v", err)
	}
	parentData := []byte("parent-block-payload")
	parentRef, _, err := vol.PutBlock(ctx, parentData, &block.PutOpts{Refs: []*block.BlockRef{childRef}, RefsKnown: true})
	if err != nil {
		t.Fatalf("put parent: %v", err)
	}
	unverifiedData := []byte("unverified-block-payload")
	unverifiedRef, _, err := vol.PutBlock(ctx, unverifiedData, &block.PutOpts{Refs: []*block.BlockRef{childRef}, RefsKnown: false})
	if err != nil {
		t.Fatalf("put unverified: %v", err)
	}
	corruptData := []byte("corrupt-block-payload")
	corruptRef, _, err := vol.PutBlock(ctx, corruptData, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatalf("put corrupt: %v", err)
	}
	absentRef, err := block.BuildBlockRef([]byte("never-stored"), nil)
	if err != nil {
		t.Fatalf("build absentRef: %v", err)
	}

	// Overwrite corruptRef's stored value in s4db so block.VerifyRead fails.
	rm, err := corruptRef.MarshalKey()
	if err != nil {
		t.Fatalf("MarshalKey: %v", err)
	}
	wtx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("corrupt write tx: %v", err)
	}
	if err := wtx.Set(ctx, kvKey.GetBlockKey(rm), []byte("tampered-bytes")); err != nil {
		wtx.Discard()
		t.Fatalf("tamper Set: %v", err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatalf("tamper Commit: %v", err)
	}

	// Batch-read healthy, unverified, absent, invalid, and corrupt refs in one chunk.
	bgCtx := block.WithBackground(ctx)
	invalidRef := &block.BlockRef{}
	refs := []*block.BlockRef{parentRef, unverifiedRef, absentRef, corruptRef, invalidRef}
	got := make([]*block.StoredBlock, len(refs))
	gotErrs := make([]error, len(refs))
	err = vol.GetStoredBlockBatch(bgCtx, refs, func(i int, stored *block.StoredBlock, berr error) error {
		got[i], gotErrs[i] = stored, berr
		return nil
	})
	if err != nil {
		t.Fatalf("GetStoredBlockBatch: %v", err)
	}
	if gotErrs[0] != nil || got[0] == nil || !bytes.Equal(got[0].Data, parentData) || got[0].RefsSource != block.RefsAsserted || len(got[0].Refs) != 1 || !got[0].Refs[0].EqualsRef(childRef) {
		t.Fatalf("parent slot mismatch: stored=%+v err=%v", got[0], gotErrs[0])
	}
	if gotErrs[1] != nil || got[1] == nil || !bytes.Equal(got[1].Data, unverifiedData) || got[1].RefsSource != block.RefsListed || len(got[1].Refs) != 1 {
		t.Fatalf("unverified slot mismatch: stored=%+v err=%v", got[1], gotErrs[1])
	}
	if gotErrs[2] != nil || got[2] != nil {
		t.Fatalf("absent slot mismatch: stored=%+v err=%v", got[2], gotErrs[2])
	}
	if !errors.Is(gotErrs[3], block.ErrBlockCorrupt) || got[3] != nil {
		t.Fatalf("corrupt slot err = %v, stored = %+v, want ErrBlockCorrupt", gotErrs[3], got[3])
	}
	if gotErrs[4] == nil || got[4] != nil {
		t.Fatalf("invalid slot err = %v, stored = %+v, want error", gotErrs[4], got[4])
	}

	// Cancelled context stops GetStoredBlockBatch cleanly.
	cancelCtx, cancel := context.WithCancel(bgCtx)
	cancel()
	if err := vol.GetStoredBlockBatch(cancelCtx, refs[:2], func(int, *block.StoredBlock, error) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled GetStoredBlockBatch err = %v, want context.Canceled", err)
	}

	// Open a pinned read scope (scopedStoreReader) and commit a new block after
	// it opens; the scope must keep reading its pinned snapshot without seeing
	// the concurrent write, while rejecting writes and post-release reads.
	scoped, release, err := vol.BeginReadOperation(bgCtx)
	if err != nil {
		t.Fatalf("BeginReadOperation: %v", err)
	}
	laterData := []byte("written-after-scope-opened")
	laterRef, _, err := vol.PutBlock(ctx, laterData, &block.PutOpts{RefsKnown: true})
	if err != nil {
		release()
		t.Fatalf("put later block: %v", err)
	}
	exists, err := scoped.GetBlockExistsBatch(bgCtx, []*block.BlockRef{parentRef, laterRef, absentRef})
	if err != nil {
		release()
		t.Fatalf("scoped GetBlockExistsBatch: %v", err)
	}
	if !exists[0] || exists[1] || exists[2] {
		release()
		t.Fatalf("scoped exists = %v, want [true false false]", exists)
	}
	if _, _, err := scoped.PutBlock(bgCtx, []byte("ro"), nil); !errors.Is(err, block_store_kvtx.ErrReadOperationReadOnly) {
		release()
		t.Fatalf("scoped PutBlock err = %v, want ErrReadOperationReadOnly", err)
	}
	if err := scoped.SetRoots(bgCtx, nil, nil); !errors.Is(err, block_store_kvtx.ErrReadOperationReadOnly) {
		release()
		t.Fatalf("scoped SetRoots err = %v, want ErrReadOperationReadOnly", err)
	}
	release()

	// After release, reads fail with ErrReadOperationClosed and fresh volume
	// reads see laterRef.
	if _, _, err := scoped.GetBlock(bgCtx, parentRef); !errors.Is(err, block_store_kvtx.ErrReadOperationClosed) {
		t.Fatalf("post-release GetBlock err = %v, want ErrReadOperationClosed", err)
	}
	if ok, err := vol.GetBlockExists(bgCtx, laterRef); err != nil || !ok {
		t.Fatalf("post-release vol GetBlockExists(laterRef) = (%v, %v), want (true, nil)", ok, err)
	}
}
