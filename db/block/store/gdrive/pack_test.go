package block_store_gdrive

import (
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/sirupsen/logrus"
)

// newTestPackStore opens a PackStore on prefix p/ of the fake Drive through a
// client of its own until the test ends. It keeps every pack, as a backup
// does.
func newTestPackStore(t *testing.T, srv *gdrivetest.Server, opts *block_store_s3.PackStoreOptions) *block_store_s3.PackStore {
	t.Helper()
	if opts == nil {
		opts = &block_store_s3.PackStoreOptions{}
	}
	opts.KeepPacks = true
	store := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), newTestClient(t, srv, unit), "", "p/", opts)
	t.Cleanup(store.Close)
	return store
}

// TestPackStoreBatch writes a batch as one packfile and reads each block back
// with its refs, from the writing store and from a store that lists the
// folder, without a delete.
func TestPackStoreBatch(t *testing.T) {
	// Open a writing pack store on the fake Drive.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	writer := newTestPackStore(t, srv, nil)

	// Write a root and child together with their reference edge.
	child, root := []byte("child"), []byte("root")
	childRef, err := block.BuildBlockRef(child, nil)
	if err != nil {
		t.Fatal(err)
	}
	rootRef, err := block.BuildBlockRef(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.PutBlockBatch(ctx, []*block.PutBatchEntry{
		{Ref: childRef, Data: child, RefsKnown: true},
		{Ref: rootRef, Data: root, Refs: []*block.BlockRef{childRef}, RefsKnown: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The batch is one packfile and its entry, each in its folder.
	if len(srv.Lookup("p/packs")) != 1 || len(srv.Lookup("p/entries")) != 1 {
		t.Fatalf("folders packs %v entries %v", srv.Lookup("p/packs"), srv.Lookup("p/entries"))
	}
	if srv.Count(gdrivetest.KindMultipart) != 2 {
		t.Fatalf("%d uploads; want the packfile and its entry", srv.Count(gdrivetest.KindMultipart))
	}

	// Read the batch through the writing store and a fresh one.
	reader := newTestPackStore(t, srv, nil)
	for _, store := range []*block_store_s3.PackStore{writer, reader} {
		stored, err := store.GetStoredBlock(ctx, rootRef)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || string(stored.Data) != "root" || len(stored.Refs) != 1 || !stored.Refs[0].EqualsRef(childRef) {
			t.Fatalf("stored root = %v", stored)
		}
		exists, err := store.GetBlockExistsBatch(ctx, []*block.BlockRef{childRef, rootRef})
		if err != nil || !slices.Equal(exists, []bool{true, true}) {
			t.Fatalf("exists = %v, %v", exists, err)
		}
	}

	// A missing block is no stored block, and nothing was deleted.
	missing, err := block.BuildBlockRef([]byte("missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := reader.GetStoredBlock(ctx, missing); err != nil || stored != nil {
		t.Fatalf("missing block = %v, %v", stored, err)
	}
	if srv.Count(gdrivetest.KindDelete) != 0 {
		t.Fatal("the pack store deleted")
	}
}

// TestPackStoreFindsLaterPacks checks the refresh finds a packfile another
// store wrote after the first listing.
func TestPackStoreFindsLaterPacks(t *testing.T) {
	// Open a reader refreshing every 20 ms and a writer.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	reader := newTestPackStore(t, srv, &block_store_s3.PackStoreOptions{RefreshInterval: 20 * time.Millisecond})
	writer := newTestPackStore(t, srv, nil)

	// Write the first packfile and load the reader's manifest.
	first, _, err := writer.PutBlock(ctx, []byte("first"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if exists, err := reader.GetBlockExists(ctx, first); err != nil || !exists {
		t.Fatalf("first exists = %v, %v", exists, err)
	}

	// Write a later packfile and look for it until the refresh lists it.
	second, _, err := writer.PutBlock(ctx, []byte("second"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		data, found, err := reader.GetBlock(ctx, second)
		if err != nil {
			t.Fatal(err)
		}
		if found {
			if string(data) != "second" {
				t.Fatalf("second = %q", data)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the refresh never found the later packfile")
		}
	}
}

// TestPackStoreMissDoesNotList checks repeated misses make no Drive call
// after the first listing.
func TestPackStoreMissDoesNotList(t *testing.T) {
	// Load the manifest with one lookup.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	store := newTestPackStore(t, srv, nil)
	if _, _, err := newTestPackStore(t, srv, nil).PutBlock(ctx, []byte("present"), nil); err != nil {
		t.Fatal(err)
	}
	missing, err := block.BuildBlockRef([]byte("missing"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if exists, err := store.GetBlockExists(ctx, missing); err != nil || exists {
		t.Fatalf("missing exists = %v, %v", exists, err)
	}

	// Miss again: Drive sees no listing.
	lists := srv.Count(gdrivetest.KindList)
	for range 3 {
		if exists, err := store.GetBlockExists(ctx, missing); err != nil || exists {
			t.Fatalf("missing exists = %v, %v", exists, err)
		}
	}
	if n := srv.Count(gdrivetest.KindList) - lists; n != 0 {
		t.Fatalf("misses made %d listings", n)
	}
}

// TestPackStoreLargePackFaults writes a packfile larger than a chunk while
// Drive drops a chunk, forgets a session and rate limits, and reads it back
// from a fresh store.
func TestPackStoreLargePackFaults(t *testing.T) {
	// Fail the resumable upload at its chunks.
	ctx := t.Context()
	srv := gdrivetest.New(t)
	srv.Inject(gdrivetest.ChunkAt(unit), gdrivetest.DropFault(unit/2))
	srv.Inject(gdrivetest.OfKind(gdrivetest.KindChunk), gdrivetest.ServerErrorFault(), gdrivetest.TooManyRequestsFault())
	srv.Inject(gdrivetest.ChunkAt(2*unit), gdrivetest.SessionGoneFault())

	// Write a block that makes the packfile span chunks.
	data := randomData(t, 3*unit+1234)
	ref, _, err := newTestPackStore(t, srv, nil).PutBlock(ctx, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	if srv.Count(gdrivetest.KindResumable) < 2 || srv.PendingFaults() != 0 {
		t.Fatalf("%d sessions, %d faults never met", srv.Count(gdrivetest.KindResumable), srv.PendingFaults())
	}
	if n := len(srv.Lookup("p/packs")); n != 1 {
		t.Fatalf("%d packfiles", n)
	}

	// Read it back from a fresh store, which made no delete.
	got, found, err := newTestPackStore(t, srv, nil).GetBlock(ctx, ref)
	if err != nil || !found || !slices.Equal(got, data) {
		t.Fatalf("large block found %v, %v", found, err)
	}
	if srv.Count(gdrivetest.KindDelete) != 0 {
		t.Fatal("the pack store deleted")
	}
}
