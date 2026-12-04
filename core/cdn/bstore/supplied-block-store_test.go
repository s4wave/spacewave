package cdn_bstore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/cdn"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// TestRootBlockStoresPublishAgedPointerRefresh verifies that a block read past
// the pointer TTL publishes the re-fetched pointer to WaitPointer on both the
// owning and the supplied store, so a World head over either store follows a
// root that replaced its packs.
func TestRootBlockStoresPublishAgedPointerRefresh(t *testing.T) {
	// Serve an initial root pointer for the Space.
	ctx := t.Context()
	oldPtr := &cdn.CdnRootPointer{SpaceId: testSpaceID}
	srv := newTestCdnServer(t, testSpaceID, encodePointer(t, oldPtr), nil)
	hs := httptest.NewServer(http.HandlerFunc(srv.handle))
	t.Cleanup(hs.Close)

	// Open the owning store and a supplied store reading through it.
	owner, err := NewCdnBlockStore(Options{
		CdnBaseURL: hs.URL,
		SpaceID:    testSpaceID,
		HttpClient: hs.Client(),
		PointerTTL: time.Nanosecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	supplied, err := NewSuppliedBlockStore(SuppliedOptions{
		CdnBaseURL: hs.URL,
		SpaceID:    testSpaceID,
		HttpClient: hs.Client(),
		PointerTTL: time.Nanosecond,
		Store:      block_store.NewStore(testSpaceID, owner),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fetch the initial pointer into both stores.
	for _, store := range []RootBlockStore{owner, supplied} {
		if _, err := store.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Publish a root that replaced the Space's packs.
	newPtr := &cdn.CdnRootPointer{
		SpaceId: testSpaceID,
		Packs:   []*packfile.PackfileEntry{{Id: "01kcdnpack0000000000000009"}},
	}
	srv.pointer = encodePointer(t, newPtr)
	time.Sleep(time.Millisecond)

	// A read through each store wakes its pointer watcher with the new root.
	ref, err := block.BuildBlockRef([]byte("absent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []RootBlockStore{owner, supplied} {
		if _, err := store.GetBlockExists(ctx, ref); err != nil {
			t.Fatal(err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		got, err := store.WaitPointer(waitCtx, oldPtr)
		cancel()
		if err != nil {
			t.Fatalf("%T WaitPointer: %v", store, err)
		}
		if !got.EqualVT(newPtr) {
			t.Fatalf("%T pointer = %v, want %v", store, got, newPtr)
		}
	}
}

// TestSuppliedBlockStoreKeepsCheckpointFloorAcrossRestart checks that a
// supplied store reopened over its pointer store refuses an older signed
// checkpoint, as a restarted process would be served by a rolled-back origin.
func TestSuppliedBlockStoreKeepsCheckpointFloorAcrossRestart(t *testing.T) {
	// Serve checkpoint 5 of a Space whose signer the readers trust.
	ctx := t.Context()
	key, signer := newTestSigner(t)
	h3, h5 := signedTestPointer(t, key, 3, 0), signedTestPointer(t, key, 5, 0)
	srv := newTestCdnServer(t, testSpaceID, encodePointer(t, h5), nil)
	hs := httptest.NewServer(http.HandlerFunc(srv.handle))
	t.Cleanup(hs.Close)

	// Open supplied stores over one pointer store, as one process's restarts.
	pointerStore := &failingKvtxStore{Store: store_kvtx_inmem.NewStore()}
	blocks := block_store.NewStore(testSpaceID, block_store_inmem.NewInmemBlock(
		store_kvkey.NewDefaultKVKey(),
		store_kvtx_inmem.NewStore(),
		hash.HashType_HashType_SHA256,
		false,
	))
	trusted := []peer.ID{signer}
	open := func() *SuppliedBlockStore {
		store, err := NewSuppliedBlockStore(SuppliedOptions{
			CdnBaseURL:        hs.URL,
			SpaceID:           testSpaceID,
			CheckpointSigners: trusted,
			HttpClient:        hs.Client(),
			PointerStore:      pointerStore,
			Store:             blocks,
		})
		if err != nil {
			t.Fatal(err)
		}
		return store
	}

	// The first start admits checkpoint 5.
	if _, err := open().Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// After a restart, the origin rolls back to checkpoint 3. While the
	// pointer store cannot be read, the floor is unknown, so nothing is read.
	srv.pointer = encodePointer(t, h3)
	restarted := open()
	pointerStore.fail.Store(true)
	if ptr, err := restarted.Refresh(ctx); err == nil {
		t.Fatalf("restarted store read %v without its floor", ptr)
	}

	// Once the pointer store reads again, checkpoint 3 is refused.
	pointerStore.fail.Store(false)
	if _, err := restarted.Refresh(ctx); !errors.Is(err, ErrRootPointerRollback) {
		t.Fatalf("restarted store read checkpoint 3: %v", err)
	}

	// The stored checkpoint's signer leaves the trusted set. After a restart,
	// an older checkpoint from the signer that replaced it is refused, and
	// that signer's next checkpoint is admitted.
	nextKey, next := newTestSigner(t)
	trusted = []peer.ID{next}
	srv.pointer = encodePointer(t, signedTestPointer(t, nextKey, 4, 1))
	rotated := open()
	if _, err := rotated.Refresh(ctx); !errors.Is(err, ErrRootPointerRollback) {
		t.Fatalf("store after the signer change read checkpoint 4: %v", err)
	}
	srv.pointer = encodePointer(t, signedTestPointer(t, nextKey, 6, 1))
	if _, err := rotated.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
}

// failingKvtxStore is a kvtx.Store whose transactions fail while fail is set.
type failingKvtxStore struct {
	kvtx.Store
	fail atomic.Bool
}

// NewTransaction fails while fail is set, else opens one on the store.
func (s *failingKvtxStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	if s.fail.Load() {
		return nil, errors.New("pointer store unavailable")
	}
	return s.Store.NewTransaction(ctx, write)
}

// TestPointerTrustSetSigners checks that replacing the signers admits the new
// writer's next checkpoint, refuses the old writer's, and keeps the floor.
func TestPointerTrustSetSigners(t *testing.T) {
	// Admit checkpoint 2 from the first writer.
	oldKey, oldSigner := newTestSigner(t)
	newKey, newSigner := newTestSigner(t)
	trust := NewPointerTrust(testSpaceID, []peer.ID{oldSigner})
	if err := trust.Admit(signedTestPointer(t, oldKey, 2, 0)); err != nil {
		t.Fatal(err)
	}

	// Hand the Space to the second writer.
	trust.SetSigners([]peer.ID{newSigner})
	if err := trust.Admit(signedTestPointer(t, oldKey, 3, 0)); !errors.Is(err, ErrRootPointerUntrusted) {
		t.Fatalf("old writer after the handoff: %v", err)
	}
	if err := trust.Admit(signedTestPointer(t, newKey, 1, 0)); !errors.Is(err, ErrRootPointerRollback) {
		t.Fatalf("new writer below the floor: %v", err)
	}
	if err := trust.Admit(signedTestPointer(t, newKey, 3, 0)); err != nil {
		t.Fatalf("new writer's next checkpoint: %v", err)
	}

	// Restoring takes the old writer's stored checkpoint, but never one
	// without a signature.
	if err := trust.Restore(signedTestPointer(t, oldKey, 4, 0)); err != nil {
		t.Fatalf("restore the old writer's checkpoint: %v", err)
	}
	unsigned := signedTestPointer(t, oldKey, 9, 0)
	unsigned.GetCheckpoint().Signatures = nil
	unsigned.GetCheckpoint().Commit = []*sobject.SOControlMessage{{}}
	if err := trust.Restore(unsigned); !errors.Is(err, ErrRootPointerUntrusted) {
		t.Fatalf("restore an unsigned checkpoint: %v", err)
	}
	if err := trust.Admit(signedTestPointer(t, newKey, 5, 0)); err != nil {
		t.Fatalf("new writer above the restored floor: %v", err)
	}
}
