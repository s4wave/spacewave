package kvtx_block

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/sirupsen/logrus"
)

// TestStore tests the kvtx block store.
func TestStore(t *testing.T) {
	// Create a logger for the KV Store testbed.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start a testbed for KV Store operations.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the KV Store.
	bls, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Construct the KV Store with a root commit callback.
	st, err := NewStore(ctx, le, bls, func(nref *bucket.ObjectRef) error {
		le.Infof("root ref committed: %v", nref.MarshalString())
		return nil
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Exercise the KV Store transaction contract.
	if err := kvtx_kvtest.TestAll(ctx, st); err != nil {
		t.Fatal(err.Error())
	}
}

// TestFailedCursorSwap keeps the previous generation live when the next root
// cannot be read, and releases it once after the last reader finishes.
func TestFailedCursorSwap(t *testing.T) {
	// Keep a reader on the initial empty store.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	root, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	store, err := NewStore(ctx, le, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Discard()

	// A missing block must not replace the store's snapshot or take its release.
	missing, err := block.BuildBlockRef([]byte("absent"), nil)
	if err != nil {
		t.Fatal(err)
	}
	bad := root.Clone()
	defer bad.Release()
	bad.SetRootRef(missing)
	if err := store.SetRootCursor(ctx, bad, func() { t.Error("released after failed replacement") }); err == nil {
		t.Fatal("accepted missing root")
	}
	if !store.GetRootRef().EqualsRef(root.GetRef()) {
		t.Fatal("failed replacement changed the root")
	}

	// Closing a store with an open reader defers the release until Discard.
	releases := 0
	store.ReleaseRoot(func() { releases++ })
	if releases != 0 {
		t.Fatal("released before reader finished")
	}
	reader.Discard()
	reader.Discard()
	if releases != 1 {
		t.Fatalf("released %d times, want one", releases)
	}
}

// failingReads is a block store whose reads fail once fail is set.
type failingReads struct {
	block.StoreOps
	fail *atomic.Bool
}

// errReadFailed is the failure failingReads injects.
var errReadFailed = errors.New("injected block read failure")

// GetBlock fails or reads the wrapped store.
func (f *failingReads) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if f.fail.Load() {
		return nil, false, errReadFailed
	}
	return f.StoreOps.GetBlock(ctx, ref)
}

// GetStoredBlock fails or reads the wrapped store.
func (f *failingReads) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	if f.fail.Load() {
		return nil, errReadFailed
	}
	return f.StoreOps.GetStoredBlock(ctx, ref)
}

// readStoreKey reads one key of the store in a new read transaction.
func readStoreKey(t *testing.T, store *Store, key string) (string, bool) {
	// Open a reader on the published root.
	t.Helper()
	tx, err := store.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read the key.
	value, found, err := tx.Get(t.Context(), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return string(value), found
}

// TestCommitPublishesConfirmedRoot checks that Commit, the confirmed root and
// the readers agree when the new root cannot be read back: either the commit
// function confirmed the root and readers see it, or the commit failed, the
// function was not called and readers keep the old root.
func TestCommitPublishesConfirmedRoot(t *testing.T) {
	for _, tc := range []struct {
		name string
		// beforeConfirm fails the reads from the write's end, not from the
		// commit function on.
		beforeConfirm bool
	}{
		{name: "reads fail once confirmed"},
		{name: "reads fail before confirming", beforeConfirm: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Open a root whose reads can fail, without a cache to hide it.
			ctx := t.Context()
			le := logrus.NewEntry(logrus.New())
			tb, err := testbed.NewTestbed(ctx, le)
			if err != nil {
				t.Fatal(err)
			}
			defer tb.Release()
			root, err := tb.BuildEmptyCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Release()
			root.SetDecodedBlockCache(nil)
			var fail, failWrites atomic.Bool
			if err := root.WrapTransactionStore(ctx, func(_ context.Context, store block.StoreOps) (block.StoreOps, error) {
				return &failingReads{StoreOps: store, fail: &fail}, nil
			}); err != nil {
				t.Fatal(err)
			}

			// Record what the commit function confirms, as a caller that
			// persists the root does.
			var confirmed *bucket.ObjectRef
			store, err := NewStore(ctx, le, root, func(ref *bucket.ObjectRef) error {
				confirmed = ref.Clone()
				fail.Store(failWrites.Load())
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			set := func(value string) error {
				tx, err := store.NewTransaction(ctx, true)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Discard()
				if err := tx.Set(ctx, []byte("key"), []byte(value)); err != nil {
					t.Fatal(err)
				}
				fail.Store(tc.beforeConfirm && failWrites.Load())
				return tx.Commit(ctx)
			}
			if err := set("old"); err != nil {
				t.Fatal(err)
			}
			old := confirmed

			// Commit again while the reads fail.
			failWrites.Store(true)
			err = set("new")
			fail.Store(false)

			// Require one outcome from the commit, the function and the readers.
			want := "new"
			if confirmed.EqualsRef(old) {
				want = "old"
			}
			if (err == nil) != (want == "new") {
				t.Fatalf("Commit = %v after confirming the root of %q", err, want)
			}
			if !store.GetRootRef().EqualsRef(confirmed) {
				t.Fatal("the store is not at the confirmed root")
			}
			if got, found := readStoreKey(t, store, "key"); !found || got != want {
				t.Fatalf("key = %q, %v, want %q", got, found, want)
			}
		})
	}
}
