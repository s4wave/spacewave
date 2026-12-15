package kvtx_block_pagetree

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// TestInlineValueLimit checks where a value lives: a value of up to
// InlineValueLimit bytes in its leaf, so a commit writes one page per level,
// and a longer one in a Blob of its own beside the leaf.
func TestInlineValueLimit(t *testing.T) {
	// Build a tree with room in its leaves, so no value spills.
	ctx := t.Context()
	keys := graphKeys(3000, 31)
	tt := newTestTree(t)
	tt.set(keys, nil)
	height := int64(len(tt.levels()))

	for i, size := range []int{1, 1023, 1024, 1025, 4096} {
		// Store the value and count the blocks its commit writes.
		value := testValue(size, uint64(size))
		tt.store.reset()
		tt.update(func(tx *Tx) {
			if err := tx.Set(ctx, keys[i], value); err != nil {
				t.Fatal(err)
			}
		})
		extra := tt.store.puts.Load() - height - 1
		if inline := size <= 1024; inline != (extra == 0) {
			t.Fatalf("value of %d bytes wrote %d blocks beside its pages", size, extra)
		}

		// Read it back as bytes, and a long one through its Blob too.
		tx := tt.read()
		got, found, err := tx.Get(ctx, keys[i])
		if err != nil || !found || !bytes.Equal(got, value) {
			t.Fatalf("value of %d bytes reads back as %d bytes, found=%v: %v", size, len(got), found, err)
		}
		cursor, err := tx.GetCursorAtKey(ctx, keys[i])
		if err != nil {
			t.Fatal(err)
		}
		if size > 1024 {
			root, err := blob.UnmarshalBlob(ctx, cursor)
			if err != nil || root.GetTotalSize() != uint64(size) {
				t.Fatalf("value of %d bytes is a Blob of %d bytes: %v", size, root.GetTotalSize(), err)
			}
		}
		tx.Discard()
	}
}

// TestWrittenReferencesReachEveryBlock checks the references each block is
// written with, which the store's garbage collector follows. A copy of only
// the blocks those references reach from the root must hold the whole tree:
// every page, spilled value, Blob and referenced block.
func TestWrittenReferencesReachEveryBlock(t *testing.T) {
	// Store values of every kind, over several commits so that pages are
	// rewritten around values they keep.
	ctx := t.Context()
	keys := graphKeys(4000, 41)
	sizes := []int{0, 30, 400, 900, 1024, 1025, 5000}
	tt := newTestTree(t)
	model := make(map[string][]byte)
	for round := range 4 {
		tt.update(func(tx *Tx) {
			for i := round; i < len(keys); i += 4 - round {
				value := testValue(sizes[(i+round)%len(sizes)], uint64(i))
				if err := tx.Set(ctx, keys[i], value); err != nil {
					t.Fatal(err)
				}
				model[string(keys[i])] = value
			}
		})
	}

	// Reference a block the caller stored from one more key.
	linked := []byte("linked/block")
	model[string(linked)] = testValue(300, 99)
	linkedRef, _, err := tt.store.PutBlock(ctx, model[string(linked)], nil)
	if err != nil {
		t.Fatal(err)
	}
	tt.update(func(tx *Tx) {
		_, cursor := block.NewTransaction(tt.store, nil, linkedRef, nil)
		if err := tx.SetCursorAtKey(ctx, linked, cursor, false); err != nil {
			t.Fatal(err)
		}
	})

	// Copy the blocks the recorded references reach from the root.
	copied := newTestStore()
	pending := []*block.BlockRef{tt.ref}
	seen := make(map[string]struct{})
	for len(pending) != 0 {
		ref := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		id := ref.MarshalString()
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}

		// Copy the block and queue what it was written to reference.
		data, found, err := tt.store.StoreOps.GetBlock(ctx, ref)
		if err != nil || !found {
			t.Fatalf("block %s: found=%v: %v", id, found, err)
		}
		if _, _, err := copied.StoreOps.PutBlock(ctx, data, nil); err != nil {
			t.Fatal(err)
		}
		pending = append(pending, tt.store.refs[id]...)
	}
	t.Logf("references reach %d of %d blocks written", len(seen), len(tt.store.refs))

	// The copy holds every entry, the linked block among them.
	if len(seen) == len(tt.store.refs) {
		t.Fatal("no block was superseded, so the sweep proves nothing")
	}
	swept := &testTree{tb: t, store: copied, ref: tt.ref}
	tx := swept.read()
	defer tx.Discard()
	checkModel(t, tx, model)
}
