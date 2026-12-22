package kvtx_block_pagetree

import (
	"errors"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/kvtx"
)

// TestLoaderMatchesSets loads values and cursors, and requires the tree that
// setting the same pairs gives.
func TestLoaderMatchesSets(t *testing.T) {
	// Set the pairs in reverse order, every third one as a block.
	ctx := t.Context()
	keys := graphKeys(3000, 5)
	slices.SortFunc(keys, slices.Compare[[]byte])
	asBlock := func(tx *Tx, value []byte) *block.Cursor {
		cursor := tx.bcs.Detach(false)
		cursor.ClearAllRefs()
		cursor.SetBlock(byteslice.NewByteSlice(&value), true)
		return cursor
	}
	set := newTestTree(t)
	set.update(func(tx *Tx) {
		for i, key := range slices.Backward(keys) {
			value := testValue(40+i%900, uint64(i))
			var err error
			if i%3 == 0 {
				err = tx.SetCursorAtKey(ctx, key, asBlock(tx, value), false)
			} else {
				err = tx.Set(ctx, key, value)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	})

	// Load the same pairs over a tree that holds something else.
	loaded := newTestTree(t)
	loaded.update(func(tx *Tx) {
		if err := tx.Set(ctx, []byte("replaced"), []byte("old")); err != nil {
			t.Fatal(err)
		}
		loader, err := tx.NewLoader(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i, key := range keys {
			value := testValue(40+i%900, uint64(i))
			if i%3 == 0 {
				err = loader.AddCursor(ctx, key, asBlock(tx, value), false)
			} else {
				err = loader.Add(ctx, key, value)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := loader.Finish(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if !loaded.ref.EqualsRef(set.ref) {
		t.Fatal("loaded tree differs from the tree of single writes")
	}
}

// TestLoaderRefusesKeysOutOfOrder refuses a repeated, smaller or empty key.
func TestLoaderRefusesKeysOutOfOrder(t *testing.T) {
	for next, want := range map[string]error{"b": ErrUnsortedKeys, "a": ErrUnsortedKeys, "": kvtx.ErrEmptyKey} {
		newTestTree(t).update(func(tx *Tx) {
			loader, err := tx.NewLoader(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := loader.Add(t.Context(), []byte("b"), nil); err != nil {
				t.Fatal(err)
			}
			if err := loader.Add(t.Context(), []byte(next), nil); !errors.Is(err, want) {
				t.Errorf("key %q after b returned %v, want %v", next, err, want)
			}
		})
	}
}
