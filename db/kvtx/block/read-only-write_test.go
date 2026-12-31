package kvtx_block

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/sirupsen/logrus"
)

// TestReadOnlyWriteStaysPrivate checks on every tree that a write through a
// read transaction is refused and that no other reader sees it. Readers of one
// root share a tree, so a write one of them applied would reach them all with
// nothing committed.
func TestReadOnlyWriteStaysPrivate(t *testing.T) {
	for _, impl := range backendConformanceImpls() {
		t.Run(impl.String(), func(t *testing.T) {
			// Commit two keys and keep a reader open on them.
			ctx := t.Context()
			store := newImplStore(t, impl)
			writeStoreKey(t, store, "first", "old")
			writeStoreKey(t, store, "second", "old")
			open := openStoreTx(t, store, false)
			defer open.Discard()
			root := store.GetRootRef()

			// Try each write through a second read transaction.
			reader := openStoreTx(t, store, false)
			defer reader.Discard()
			for name, write := range storeWrites() {
				if err := write(ctx, reader); err != tx.ErrNotWrite {
					t.Errorf("%s through a reader = %v, want %v", name, err, tx.ErrNotWrite)
				}
			}
			if err := reader.Commit(ctx); err != tx.ErrNotWrite {
				t.Errorf("Commit of a reader = %v, want %v", err, tx.ErrNotWrite)
			}

			// The open reader, a new one and the root are as they were.
			expectStoreKeys(t, open, "first=old second=old ")
			fresh := openStoreTx(t, store, false)
			defer fresh.Discard()
			expectStoreKeys(t, fresh, "first=old second=old ")
			if !store.GetRootRef().EqualsRef(root) {
				t.Error("a reader moved the root")
			}
		})
	}
}

// TestFinishedWriterRefusesWrites checks that a writer takes no write once it
// was committed or discarded, and that readers see the commit alone.
func TestFinishedWriterRefusesWrites(t *testing.T) {
	for _, impl := range backendConformanceImpls() {
		t.Run(impl.String(), func(t *testing.T) {
			// Commit one writer and discard another.
			ctx := t.Context()
			store := newImplStore(t, impl)
			committed := openStoreTx(t, store, true)
			for _, key := range []string{"first", "second"} {
				if err := committed.Set(ctx, []byte(key), []byte("old")); err != nil {
					t.Fatal(err)
				}
			}
			if err := committed.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			discarded := openStoreTx(t, store, true)
			if err := discarded.Set(ctx, []byte("first"), []byte("staged")); err != nil {
				t.Fatal(err)
			}
			discarded.Discard()

			// Neither accepts another write.
			for name, write := range storeWrites() {
				if err := write(ctx, committed); err != tx.ErrDiscarded {
					t.Errorf("%s after Commit = %v, want %v", name, err, tx.ErrDiscarded)
				}
				if err := write(ctx, discarded); err != tx.ErrDiscarded {
					t.Errorf("%s after Discard = %v, want %v", name, err, tx.ErrDiscarded)
				}
			}
			reader := openStoreTx(t, store, false)
			defer reader.Discard()
			expectStoreKeys(t, reader, "first=old second=old ")
		})
	}
}

// storeWrites returns every write a store transaction offers, by name.
func storeWrites() map[string]func(context.Context, kvtx.BlockTx) error {
	return map[string]func(context.Context, kvtx.BlockTx) error{
		"Set": func(ctx context.Context, tx kvtx.BlockTx) error {
			return tx.Set(ctx, []byte("staged"), []byte("new"))
		},
		"Delete": func(ctx context.Context, tx kvtx.BlockTx) error {
			return tx.Delete(ctx, []byte("first"))
		},
		"SetCursorAtKey": func(ctx context.Context, tx kvtx.BlockTx) error {
			return tx.SetCursorAtKey(ctx, []byte("staged"), nil, false)
		},
		"DeleteCursorAtKey": func(ctx context.Context, tx kvtx.BlockTx) error {
			_, err := tx.DeleteCursorAtKey(ctx, []byte("second"))
			return err
		},
	}
}

// newImplStore opens a store over an empty tree of the implementation.
func newImplStore(t *testing.T, impl KVImplType) *Store {
	// Start an empty bucket.
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	root, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Release)

	// Write the empty tree, which selects the implementation.
	btx, bcs := root.BuildTransaction(nil)
	bcs.SetBlock(NewKeyValueStore(impl), true)
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	root.SetRootRef(ref)

	// Open the store on it.
	store, err := NewStore(ctx, le, root, func(*bucket.ObjectRef) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// openStoreTx opens a transaction with the block operations.
func openStoreTx(t *testing.T, store *Store, write bool) kvtx.BlockTx {
	t.Helper()
	tx, err := store.NewTransaction(t.Context(), write)
	if err != nil {
		t.Fatal(err)
	}
	return tx.(kvtx.BlockTx)
}

// writeStoreKey commits one key.
func writeStoreKey(t *testing.T, store *Store, key, value string) {
	t.Helper()
	tx := openStoreTx(t, store, true)
	defer tx.Discard()
	if err := tx.Set(t.Context(), []byte(key), []byte(value)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// expectStoreKeys checks the keys and values the transaction iterates.
func expectStoreKeys(t *testing.T, tx kvtx.BlockTx, want string) {
	// Read every entry in key order.
	t.Helper()
	var got string
	it := tx.Iterate(t.Context(), nil, true, false)
	defer it.Close()
	for it.Next() {
		value, err := it.Value()
		if err != nil {
			t.Fatal(err)
		}
		got += string(it.Key()) + "=" + string(value) + " "
	}

	// Compare them.
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("entries = %q, want %q", got, want)
	}
}
