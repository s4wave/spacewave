package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestSetCursorAtKeyWithoutBlock checks that a cursor at no block, and no
// cursor at all, store a value a fresh transaction reads back: the empty byte
// value for a Blob, and the empty reference for a block.
func TestSetCursorAtKeyWithoutBlock(t *testing.T) {
	// Store one key for each cursor and kind.
	ctx := t.Context()
	tt := newTestTree(t)
	keys := []string{"nil/blob", "nil/block", "empty/blob", "empty/block"}
	tt.update(func(tx *Tx) {
		for _, key := range keys {
			var cursor *block.Cursor
			if key[:3] != "nil" {
				_, cursor = block.NewTransaction(tt.store, nil, nil, nil)
			}
			if err := tx.SetCursorAtKey(ctx, []byte(key), cursor, key[len(key)-4:] == "blob"); err != nil {
				t.Fatalf("%s: %v", key, err)
			}
		}
	})

	// Read every key back from storage, by value, by cursor and by scan.
	tx := tt.read()
	defer tx.Discard()
	for _, key := range keys {
		value, found, err := tx.Get(ctx, []byte(key))
		if err != nil || !found || len(value) != 0 {
			t.Fatalf("%s: value of %d bytes, found=%v: %v", key, len(value), found, err)
		}
		if _, err := tx.GetCursorAtKey(ctx, []byte(key)); err != nil {
			t.Fatalf("%s: cursor: %v", key, err)
		}
	}
	it := tx.BlockIterate(ctx, nil, true, false)
	defer it.Close()
	for _, key := range []string{"empty/blob", "empty/block", "nil/blob", "nil/block"} {
		if !it.Next() || string(it.Key()) != key {
			t.Fatalf("scan stands on %q, want %q: %v", it.Key(), key, it.Err())
		}
		if value, err := it.Value(); err != nil || len(value) != 0 {
			t.Fatalf("%s: scanned value of %d bytes: %v", key, len(value), err)
		}
	}

	// A Blob without a block is the empty byte value Set stores.
	want := newTestTree(t)
	want.update(func(tx *Tx) {
		for _, key := range []string{"nil/blob", "empty/blob"} {
			if err := tx.Set(ctx, []byte(key), nil); err != nil {
				t.Fatal(err)
			}
		}
	})
	got := newTestTree(t)
	got.update(func(tx *Tx) {
		_, cursor := block.NewTransaction(got.store, nil, nil, nil)
		if err := tx.SetCursorAtKey(ctx, []byte("nil/blob"), nil, true); err != nil {
			t.Fatal(err)
		}
		if err := tx.SetCursorAtKey(ctx, []byte("empty/blob"), cursor, true); err != nil {
			t.Fatal(err)
		}
	})
	if !got.ref.EqualsRef(want.ref) {
		t.Fatal("a Blob cursor at no block is not the empty value Set stores")
	}
}

// pageBytes encodes a page of one level from raw entry bytes and a count,
// with one restart slot per restart interval pointing at the first entry.
func pageBytes(level byte, entries []byte, count uint32) []byte {
	data := append([]byte{pageFormat, level}, entries...)
	for r := uint32(0); r < (count+restartInterval-1)/restartInterval && r < 4; r++ {
		data = binary.LittleEndian.AppendUint32(data, pageHeaderSize)
	}
	return binary.LittleEndian.AppendUint32(data, count)
}

// TestDecodePageRejectsHostileCounts checks that a page with no entry, with
// a count its bytes cannot hold, or with a length that overflows an int of
// any width is malformed and never panics or allocates by the count.
func TestDecodePageRejectsHostileCounts(t *testing.T) {
	// Encode entries whose lengths run past the page.
	uv := func(vs ...uint64) []byte {
		var out []byte
		for _, v := range vs {
			out = binary.AppendUvarint(out, v)
		}
		return out
	}
	entry := func(shared, unshared, tag uint64) []byte {
		return append(uv(shared, unshared, tag), 'k', 'v', 'v', 'v')
	}
	pages := map[string][]byte{
		"empty":            nil,
		"short":            {pageFormat, 0, 0},
		"no entry":         pageBytes(0, nil, 0),
		"no entry, bytes":  pageBytes(0, entry(0, 1, 3<<kindBits), 0),
		"count max":        pageBytes(0, entry(0, 1, 3<<kindBits), 0xffffffff),
		"count 2^31":       pageBytes(0, entry(0, 1, 3<<kindBits), 1<<31),
		"count past bytes": pageBytes(0, entry(0, 1, 3<<kindBits), 3),
		"shared 2^31":      pageBytes(0, entry(1<<31, 1, 3<<kindBits), 1),
		"shared 2^63":      pageBytes(0, entry(1<<63, 1, 3<<kindBits), 1),
		"suffix 2^31-1":    pageBytes(0, entry(0, 1<<31-1, 3<<kindBits), 1),
		"suffix 2^32+1":    pageBytes(0, entry(0, 1<<32+1, 3<<kindBits), 1),
		"suffix 2^64-1":    pageBytes(0, entry(0, 1<<64-1, 3<<kindBits), 1),
		"payload 2^31-1":   pageBytes(0, entry(0, 1, (1<<31-1)<<kindBits), 1),
		"payload 2^32+3":   pageBytes(0, entry(0, 1, (1<<32+3)<<kindBits), 1),
		"payload 2^61-1":   pageBytes(0, entry(0, 1, (1<<61-1)<<kindBits), 1),
		"sum wraps 2^32":   pageBytes(0, entry(0, 1<<31, (1<<31)<<kindBits), 1),
		"sum wraps 2^64":   pageBytes(0, entry(0, 1<<63, (1<<60)<<kindBits), 1),
		"tag 2^64-1":       pageBytes(0, entry(0, 1, 1<<64-1), 1),
	}

	// The well-formed entry the cases damage decodes, so each case fails
	// for its own fault.
	good := pageBytes(0, entry(0, 1, 3<<kindBits), 1)
	if err := (&Page{}).UnmarshalVT(good); err != nil {
		t.Fatalf("well-formed page: %v", err)
	}

	// Every damaged page is malformed, to a decode and to a reference scan.
	for name, data := range pages {
		if err := (&Page{}).UnmarshalVT(data); !errors.Is(err, ErrMalformedPage) {
			t.Fatalf("%s: decode returned %v", name, err)
		}
		if _, _, err := PageRefs(data); !errors.Is(err, ErrMalformedPage) {
			t.Fatalf("%s: reference scan returned %v", name, err)
		}
	}

	// A page with no entry has no encoding either.
	if _, err := (&Page{}).MarshalVT(); !errors.Is(err, ErrMalformedPage) {
		t.Fatalf("empty page encodes: %v", err)
	}
}

// TestFlushAfterParentWrite checks a tree on a block transaction its owner
// writes: after the owner writes the transaction, which drains the staging
// store, a second Flush and the reads after it see both passes.
func TestFlushAfterParentWrite(t *testing.T) {
	// Open a tree whose owner writes the transaction.
	ctx := t.Context()
	store := newTestStore()
	btx, cursor := block.NewTransaction(store, nil, nil, nil)
	tx, err := NewTx(ctx, cursor, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Apply three passes with an owner write between each two, over enough
	// keys that a pass reads pages the pass before it wrote.
	keys := graphKeys(6000, 71)
	model := make(map[string][]byte)
	for pass := range 3 {
		for i := pass; i < len(keys); i += 3 {
			value := testValue([]int{0, 40, 900, 1500}[i%4], uint64(i))
			if err := tx.Set(ctx, keys[i], value); err != nil {
				t.Fatal(err)
			}
			model[string(keys[i])] = value
		}
		if err := tx.Flush(ctx); err != nil {
			t.Fatalf("pass %d: flush: %v", pass, err)
		}
		checkModel(t, tx, model)
		if _, _, err := btx.WriteAtRoot(ctx, false, cursor); err != nil {
			t.Fatalf("pass %d: owner write: %v", pass, err)
		}
		checkModel(t, tx, model)
	}

	// A write buffered over the drained store reads through too.
	if err := tx.Set(ctx, keys[0], []byte("last")); err != nil {
		t.Fatal(err)
	}
	model[string(keys[0])] = []byte("last")
	checkModel(t, tx, model)

	// The committed tree holds every pass.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	stored := &testTree{tb: t, store: store, ref: ref}
	rtx := stored.read()
	defer rtx.Discard()
	checkModel(t, rtx, model)
}

// TestValueCursorWritableAfterFlush checks that a write transaction hands out
// value cursors a caller can change and set back, once a Flush or a
// ReplaceAll has moved its reads onto the read-only staging view.
func TestValueCursorWritableAfterFlush(t *testing.T) {
	for _, mode := range []string{"flush", "replace-all", "stored"} {
		t.Run(mode, func(t *testing.T) {
			// Store a block value and a Blob value beside filler keys.
			ctx := t.Context()
			tt := newTestTree(t)
			long := testValue(5000, 3)
			seed := func(tx *Tx) {
				// Set the block by cursor and the Blob by its bytes.
				_, cursor := block.NewTransaction(tt.store, nil, nil, nil)
				cursor.SetBlock(block_mock.NewExample("before"), true)
				if err := tx.SetCursorAtKey(ctx, []byte("block"), cursor, false); err != nil {
					t.Fatal(err)
				}
				if err := tx.Set(ctx, []byte("blob"), long); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "stored" {
				tt.update(seed)
			}

			tt.update(func(tx *Tx) {
				// Move the transaction's reads onto the staging store.
				switch mode {
				case "flush":
					seed(tx)
					if err := tx.Flush(ctx); err != nil {
						t.Fatal(err)
					}
				case "replace-all":
					err := tx.ReplaceAll(ctx, func(yield func([]byte, []byte) bool) {
						yield([]byte("filler"), []byte("x"))
					})
					if err != nil {
						t.Fatal(err)
					}
					seed(tx)
					if err := tx.Flush(ctx); err != nil {
						t.Fatal(err)
					}
				}

				// Change the block through its cursor and set it at two keys.
				cursor, err := tx.GetCursorAtKey(ctx, []byte("block"))
				if err != nil || cursor == nil {
					t.Fatalf("block cursor %v: %v", cursor, err)
				}
				if cursor.GetTransaction().IsReadOnly() {
					t.Fatal("a write transaction returned a read-only value cursor")
				}
				example, err := block_mock.UnmarshalExample(ctx, cursor)
				if err != nil || example.GetMsg() != "before" {
					t.Fatalf("block reads %q: %v", example.GetMsg(), err)
				}
				cursor.SetBlock(block_mock.NewExample("after"), true)
				for _, key := range []string{"block", "copy"} {
					if err := tx.SetCursorAtKey(ctx, []byte(key), cursor, false); err != nil {
						t.Fatalf("set %s: %v", key, err)
					}
				}

				// Move the Blob to another key through an iterator's cursor,
				// and take the deleted block's cursor.
				it := tx.BlockIterate(ctx, []byte("blo"), true, false)
				if !it.Next() || string(it.Key()) != "blob" {
					t.Fatalf("iterator stands on %q: %v", it.Key(), it.Err())
				}
				blobCursor := it.ValueCursor()
				it.Close()
				if blobCursor.GetTransaction().IsReadOnly() {
					t.Fatal("an iterator of a write transaction returned a read-only cursor")
				}
				if err := tx.SetCursorAtKey(ctx, []byte("moved"), blobCursor, true); err != nil {
					t.Fatal(err)
				}

				// Apply the writes, then revive the block a delete returns.
				if err := tx.Flush(ctx); err != nil {
					t.Fatal(err)
				}
				deleted, err := tx.DeleteCursorAtKey(ctx, []byte("copy"))
				if err != nil || deleted == nil || deleted.GetTransaction().IsReadOnly() {
					t.Fatalf("deleted cursor %v: %v", deleted, err)
				}
				deleted.SetBlock(block_mock.NewExample("revived"), true)
				if err := tx.SetCursorAtKey(ctx, []byte("revived"), deleted, false); err != nil {
					t.Fatal(err)
				}
			})

			// Read the changed values back from storage.
			tx := tt.read()
			defer tx.Discard()
			for key, want := range map[string]string{"block": "after", "revived": "revived"} {
				cursor, err := tx.GetCursorAtKey(ctx, []byte(key))
				if err != nil || cursor == nil {
					t.Fatalf("%s: cursor %v: %v", key, cursor, err)
				}
				example, err := block_mock.UnmarshalExample(ctx, cursor)
				if err != nil || example.GetMsg() != want {
					t.Fatalf("%s reads %q, want %q: %v", key, example.GetMsg(), want, err)
				}
			}
			if found, err := tx.Exists(ctx, []byte("copy")); err != nil || found {
				t.Fatalf("deleted key found=%v: %v", found, err)
			}
			for _, key := range []string{"blob", "moved"} {
				value, found, err := tx.Get(ctx, []byte(key))
				if err != nil || !found || !bytes.Equal(value, long) {
					t.Fatalf("%s reads %d bytes, found=%v: %v", key, len(value), found, err)
				}
			}
		})
	}
}

// TestSetCursorFromReadOnlyTransaction checks that a block a caller changed
// at a cursor of a read-only transaction, which cannot write it, is stored
// with the tree when the caller sets it at a key.
func TestSetCursorFromReadOnlyTransaction(t *testing.T) {
	// Store a block outside the tree.
	ctx := t.Context()
	tt := newTestTree(t)
	ref, _, err := block.PutBlock(ctx, tt.store, block_mock.NewExample("before"))
	if err != nil {
		t.Fatal(err)
	}

	// Change it at a cursor of a read-only transaction and set it at a key.
	tt.update(func(tx *Tx) {
		readTx, cursor := block.NewTransaction(tt.store, nil, ref, nil)
		readTx.SetReadOnly()
		cursor.SetBlock(block_mock.NewExample("after"), true)
		if err := tx.SetCursorAtKey(ctx, []byte("key"), cursor, false); err != nil {
			t.Fatal(err)
		}
	})

	// The tree holds the changed block.
	tx := tt.read()
	defer tx.Discard()
	cursor, err := tx.GetCursorAtKey(ctx, []byte("key"))
	if err != nil || cursor == nil {
		t.Fatalf("cursor %v: %v", cursor, err)
	}
	example, err := block_mock.UnmarshalExample(ctx, cursor)
	if err != nil || example.GetMsg() != "after" {
		t.Fatalf("block reads %q, want after: %v", example.GetMsg(), err)
	}
}

// TestReplaceAllCanceledKeepsWrites checks that a ReplaceAll under a canceled
// context fails before it drops the buffered writes or replaces the Root.
func TestReplaceAllCanceledKeepsWrites(t *testing.T) {
	// Buffer writes over a stored tree.
	ctx := t.Context()
	tt := newTestTree(t)
	tt.set([][]byte{[]byte("a"), []byte("b")}, []byte("stored"))
	model := map[string][]byte{"a": []byte("stored"), "b": []byte("buffered"), "c": []byte("buffered")}
	tt.update(func(tx *Tx) {
		for _, key := range []string{"b", "c"} {
			if err := tx.Set(ctx, []byte(key), []byte("buffered")); err != nil {
				t.Fatal(err)
			}
		}

		// Replace the tree under a context canceled before the call, and
		// under one canceled while the pairs stream.
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		pairs := func(yield func([]byte, []byte) bool) { yield([]byte("z"), []byte("replaced")) }
		if err := tx.ReplaceAll(canceled, pairs); !errors.Is(err, context.Canceled) {
			t.Fatalf("replace under a canceled context returned %v", err)
		}
		if tx.Buffered() != 2 {
			t.Fatalf("a canceled replace left %d buffered writes, want 2", tx.Buffered())
		}
		checkModel(t, tx, model)
	})

	// The committed tree holds the buffered writes and not the replacement.
	tx := tt.read()
	defer tx.Discard()
	checkModel(t, tx, model)
}

// putFailStore fails block writes while fail is set.
type putFailStore struct {
	*testStore
	// fail makes every write return errPutFailed.
	fail atomic.Bool
}

// errPutFailed is the error of a write putFailStore refuses.
var errPutFailed = errors.New("put failed")

// PutBlock fails while fail is set.
func (s *putFailStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	if s.fail.Load() {
		return nil, false, errPutFailed
	}
	return s.testStore.PutBlock(ctx, data, opts)
}

// PutBlockBatch fails while fail is set.
func (s *putFailStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if s.fail.Load() {
		return nil, errPutFailed
	}
	return s.testStore.PutBlockBatch(ctx, entries)
}

// BeginReadOperation keeps reads on the store.
func (s *putFailStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// TestCommitFailedWriteSticks checks that a Commit whose write to storage
// fails does not commit the transaction: a second Commit returns the error
// and never reports a tree that was not stored, with a block transaction the
// tree owns and with one it borrows.
func TestCommitFailedWriteSticks(t *testing.T) {
	for _, owned := range []bool{true, false} {
		// Open a tree over a store that refuses writes.
		ctx := t.Context()
		store := &putFailStore{testStore: newTestStore()}
		btx, cursor := block.NewTransaction(store, nil, nil, nil)
		var own *block.Transaction
		if owned {
			own = btx
		}
		tx, err := NewTx(ctx, cursor, own, true, nil)
		if err != nil {
			t.Fatal(err)
		}

		// Fail the first Commit's write.
		model := map[string][]byte{"key": []byte("value"), "long": testValue(4000, 5)}
		for key, value := range model {
			if err := tx.Set(ctx, []byte(key), value); err != nil {
				t.Fatal(err)
			}
		}
		store.fail.Store(true)
		if err := tx.Commit(ctx); !errors.Is(err, errPutFailed) {
			t.Fatalf("owned=%v: commit over a failing store returned %v", owned, err)
		}

		// A second Commit over a store that works again still fails, as do
		// the writes after it, and the store holds no part of the tree.
		store.fail.Store(false)
		if err := tx.Commit(ctx); !errors.Is(err, errPutFailed) {
			t.Fatalf("owned=%v: second commit returned %v", owned, err)
		}
		if err := tx.Flush(ctx); !errors.Is(err, errPutFailed) {
			t.Fatalf("owned=%v: flush after a failed commit returned %v", owned, err)
		}
		if puts := store.puts.Load(); puts != 0 {
			t.Fatalf("owned=%v: a failed commit stored %d blocks", owned, puts)
		}
		tx.Discard()

		// A commit over a working store is committed once.
		btx, cursor = block.NewTransaction(store, nil, nil, nil)
		if owned {
			own = btx
		}
		tx, err = NewTx(ctx, cursor, own, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range model {
			if err := tx.Set(ctx, []byte(key), value); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("owned=%v: commit: %v", owned, err)
			}
		}
		ref, _, err := btx.Write(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		stored := &testTree{tb: t, store: store.testStore, ref: ref}
		rtx := stored.read()
		checkModel(t, rtx, model)
		rtx.Discard()
		tx.Discard()
	}
}

// TestReleaseDropsHeldKeys checks that a level builder that writes its held
// page drops the page's key bytes with its entries, so a merge that holds
// one stored page after another keeps the keys of one page at a time.
func TestReleaseDropsHeldKeys(t *testing.T) {
	// Build a stored page to hold.
	ctx := t.Context()
	w := newPageWriter(0, 0, 40)
	for i := range 40 {
		w.add(fmt.Appendf(nil, "key/%04d", i), kindInline, []byte("v"))
	}
	page := w.finish()

	// Hold and release the page again and again in one builder.
	tt := newTestTree(t)
	tt.update(func(tx *Tx) {
		b := newLevelBuilder(tx, 0, func(context.Context, pageRef) error { return nil })
		for round := range 5 {
			b.hold(page)
			if want := 40 * len("key/0000"); len(b.heldKeys) != want {
				t.Fatalf("round %d: a held page keeps %d key bytes, want %d", round, len(b.heldKeys), want)
			}
			if err := b.release(ctx); err != nil {
				t.Fatal(err)
			}
			if b.holding() || len(b.heldKeys) != 0 {
				t.Fatalf("round %d: a released page left %d key bytes", round, len(b.heldKeys))
			}
		}
	})
}

// failStore fails block reads once its budget of reads is spent.
type failStore struct {
	*testStore
	// budget is the number of reads left before reads fail. A negative
	// budget never fails.
	budget atomic.Int64
}

// BeginReadOperation keeps reads on the failing store.
func (s *failStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetBlock fails with context.Canceled once the budget is spent.
func (s *failStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if s.budget.Load() >= 0 && s.budget.Add(-1) < 0 {
		s.budget.Store(0)
		return nil, false, context.Canceled
	}
	return s.testStore.GetBlock(ctx, ref)
}

// GetStoredBlock reads through GetBlock, so the read may fail.
func (s *failStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

// TestSizeResumesAfterFailure checks that a Size that fails part way through
// its buffered keys counts each key once when it is called again.
func TestSizeResumesAfterFailure(t *testing.T) {
	// Store a tree of many leaves.
	ctx := t.Context()
	keys := graphKeys(8000, 83)
	tt := newTestTree(t)
	tt.set(keys[:4000], []byte("v"))

	for _, budget := range []int64{1, 2, 3, 5, 8, 13} {
		// Buffer inserts, overwrites and deletes spread over the leaves in a
		// transaction that has read nothing.
		store := &failStore{testStore: tt.store}
		store.budget.Store(-1)
		_, cursor := block.NewTransaction(store, nil, tt.ref, nil)
		tx, err := NewTx(ctx, cursor, nil, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := uint64(4000)
		for i := range 300 {
			switch i % 3 {
			case 0:
				err, want = tx.Set(ctx, keys[4000+i*13], []byte("new")), want+1
			case 1:
				err = tx.Set(ctx, keys[i*13], []byte("over"))
			default:
				err, want = tx.Delete(ctx, keys[i*13]), want-1
			}
			if err != nil {
				t.Fatal(err)
			}
		}

		// Fail Size until one call gets through, as a caller that retries a
		// canceled read does.
		failed := 0
		for {
			store.budget.Store(budget)
			size, err := tx.Size(ctx)
			if err != nil {
				failed++
				continue
			}
			if size != want {
				t.Fatalf("budget %d: size %d after %d failed calls, want %d", budget, size, failed, want)
			}
			break
		}
		if failed == 0 {
			t.Fatalf("budget %d: no call failed, so the retry proves nothing", budget)
		}

		// A canceled context fails the call and leaves the count right.
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if err := tx.Set(ctx, keys[7999], []byte("late")); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Size(canceled); err == nil {
			t.Fatal("size under a canceled context returned no error")
		}
		store.budget.Store(-1)
		if size, err := tx.Size(ctx); err != nil || size != want+1 {
			t.Fatalf("budget %d: size %d after a canceled call, want %d: %v", budget, size, want+1, err)
		}
		tx.Discard()
	}
}

// TestReverseSeekEmptyKey checks that a reverse iterator seeks the last key
// of its prefix for an empty key as it does for a nil one, over stored and
// buffered entries.
func TestReverseSeekEmptyKey(t *testing.T) {
	// Store keys before, in and after the prefix.
	ctx := t.Context()
	tt := newTestTree(t)
	var stored [][]byte
	for _, prefix := range []string{"a/", "m/", "z/"} {
		for i := range 400 {
			stored = append(stored, fmt.Appendf(nil, "%s%04d", prefix, i))
		}
	}
	tt.set(stored, []byte("v"))

	// Buffer one more key of the middle prefix in a write transaction.
	_, cursor := block.NewTransaction(tt.store, nil, tt.ref, nil)
	tx, err := NewTx(ctx, cursor, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(ctx, []byte("m/9999"), []byte("buffered")); err != nil {
		t.Fatal(err)
	}

	// Seek with a nil key and an empty one, with and without a prefix.
	for _, tc := range []struct{ prefix, want string }{{"m/", "m/9999"}, {"a/", "a/0399"}, {"", "z/0399"}, {"q/", ""}} {
		for _, key := range [][]byte{nil, {}} {
			it := tx.BlockIterate(ctx, []byte(tc.prefix), true, true)
			if err := it.Seek(key); err != nil {
				t.Fatal(err)
			}
			if got := string(it.Key()); it.Valid() != (tc.want != "") || got != tc.want {
				t.Fatalf("prefix %q, key %#v: seek stands on %q, want %q", tc.prefix, key, got, tc.want)
			}
			if tc.want != "" && tc.prefix == "m/" {
				if !it.Next() || string(it.Key()) != "m/0399" {
					t.Fatalf("prefix %q, key %#v: next stands on %q", tc.prefix, key, it.Key())
				}
			}
			it.Close()
		}
	}
}

// TestEqualValuesAcrossKinds checks the comparison of one key's value in two
// trees: an inline value equals the spilled value of the same bytes, differs
// from a spilled value of other bytes, and no other pair of kinds is equal
// unless its bytes are identical.
func TestEqualValuesAcrossKinds(t *testing.T) {
	// Store one value alone, where it stays inline, and among long
	// neighbors, where its leaf spills it.
	ctx := t.Context()
	value := testValue(1000, 1)
	other := testValue(1000, 2)
	build := func(value []byte, crowded bool) (*testTree, LeafValue) {
		// Write the key, and the neighbors that fill its leaf.
		tt := newTestTree(t)
		tt.update(func(tx *Tx) {
			if err := tx.Set(ctx, []byte("k/05"), value); err != nil {
				t.Fatal(err)
			}
			for i := 0; crowded && i < 12; i++ {
				if err := tx.Set(ctx, fmt.Appendf(nil, "k/1%02d", i), testValue(900, uint64(i))); err != nil {
					t.Fatal(err)
				}
			}
		})

		// Find the key's entry in its leaf.
		tx := tt.read()
		t.Cleanup(tx.Discard)
		reader, page, i, found, err := tx.find(ctx, []byte("k/05"))
		if err != nil || !found {
			t.Fatalf("key found=%v: %v", found, err)
		}
		return tt, LeafValue{Cursor: reader.Cursor(), Page: page, Index: i}
	}
	_, inline := build(value, false)
	_, spilled := build(value, true)
	_, inlineOther := build(other, false)
	_, spilledOther := build(other, true)
	if inline.Page.kind(inline.Index) != kindInline || spilled.Page.kind(spilled.Index) != kindSpilled {
		t.Fatalf("kinds are %d and %d, want inline and spilled", inline.Page.kind(inline.Index), spilled.Page.kind(spilled.Index))
	}

	// Compare every pair in both orders.
	for _, tc := range []struct {
		name string
		a, b LeafValue
		want bool
	}{
		{"inline, inline", inline, inline, true},
		{"inline, spilled", inline, spilled, true},
		{"spilled, spilled", spilled, spilled, true},
		{"inline, other inline", inline, inlineOther, false},
		{"inline, other spilled", inline, spilledOther, false},
		{"spilled, other spilled", spilled, spilledOther, false},
		{"spilled, other inline", spilled, inlineOther, false},
	} {
		for _, pair := range [][2]LeafValue{{tc.a, tc.b}, {tc.b, tc.a}} {
			equal, err := EqualValues(ctx, pair[0], pair[1])
			if err != nil || equal != tc.want {
				t.Fatalf("%s: equal=%v, want %v: %v", tc.name, equal, tc.want, err)
			}
		}
	}
}

// TestDirtyTxServesConcurrentReaders checks that goroutines may read one
// write transaction with buffered writes at once, as the readers that share
// a World's lock read its trees between writes: every lookup, cursor, count
// and scan sees the buffered writes over the stored tree. It finds shared
// scratch state under the race detector.
func TestDirtyTxServesConcurrentReaders(t *testing.T) {
	// Store a tree of a few levels.
	ctx := context.Background()
	keys := graphKeys(3000, 11)
	model := make(map[string][]byte, len(keys))
	tt := newTestTree(t)
	tt.update(func(tx *Tx) {
		for i, key := range keys[:2000] {
			model[string(key)] = testValue(40, uint64(i))
			if err := tx.Set(ctx, key, model[string(key)]); err != nil {
				t.Fatal(err)
			}
		}
	})

	// Buffer writes in a write transaction and leave them unapplied: new
	// keys, replaced values, a value long enough to be a Blob, and deletes.
	_, cursor := block.NewTransaction(tt.store, nil, tt.ref, nil)
	tx, err := NewTx(ctx, cursor, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i, key := range keys[1800:2400] {
		model[string(key)] = testValue(40+(i%3)*InlineValueLimit, uint64(i)+7)
		if err := tx.Set(ctx, key, model[string(key)]); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range keys[:200] {
		delete(model, string(key))
		if err := tx.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if tx.Buffered() != 800 {
		t.Fatalf("buffered %d writes", tx.Buffered())
	}

	// Read the transaction from several goroutines at once.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for g := range 8 {
		wg.Go(func() { errs <- readDirtyTx(ctx, tx, keys, model, g) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	// The reads applied nothing.
	if tx.Buffered() != 800 {
		t.Fatalf("reads left %d buffered writes", tx.Buffered())
	}
}

// readDirtyTx reads every key of keys from tx, starting at a place that
// differs by g, and counts and scans the tree, comparing each answer with
// model.
func readDirtyTx(ctx context.Context, tx *Tx, keys [][]byte, model map[string][]byte, g int) error {
	// Scan the keys first, which snapshots the buffered writes, before
	// any lock orders this reader after another.
	var scanned int
	err := tx.ScanPrefixKeys(ctx, nil, func(key []byte) error {
		if _, ok := model[string(key)]; !ok {
			return fmt.Errorf("scan found %s", key)
		}
		scanned++
		return nil
	})
	if err != nil || scanned != len(model) {
		return fmt.Errorf("scanned %d of %d keys, err %v", scanned, len(model), err)
	}

	// Look each key up by value, by presence and by cursor.
	for i := range keys {
		key := keys[(i+g*371)%len(keys)]
		want, ok := model[string(key)]
		got, found, err := tx.Get(ctx, key)
		if err != nil || found != ok || !bytes.Equal(got, want) {
			return fmt.Errorf("get %s: found %v, want %v, err %v", key, found, ok, err)
		}
		exists, err := tx.Exists(ctx, key)
		if err != nil || exists != ok {
			return fmt.Errorf("exists %s: %v, want %v, err %v", key, exists, ok, err)
		}
		cursor, err := tx.GetCursorAtKey(ctx, key)
		if err != nil || (cursor != nil) != ok {
			return fmt.Errorf("cursor %s: %v, want %v, err %v", key, cursor != nil, ok, err)
		}
	}

	// Count the keys, which resolves each buffered write against the tree.
	size, err := tx.Size(ctx)
	if err != nil || size != uint64(len(model)) {
		return fmt.Errorf("size %d, want %d, err %v", size, len(model), err)
	}
	return nil
}
