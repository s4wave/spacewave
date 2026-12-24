package packcopy

import (
	"fmt"
	"slices"
	"testing"

	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestFetchQueueTakesFullestPacks checks that the remote lane gives the packs
// with the most rows first, that rows which join a pack raise it, and that the
// order outlives a restart and a row queued twice.
func TestFetchQueueTakesFullestPacks(t *testing.T) {
	// Queue one, three and two blocks in three packs.
	ctx := t.Context()
	store := store_kvtx_inmem.NewStore()
	q := &fetchQueue{}
	if _, err := q.open(ctx, store, lineTyper{}); err != nil {
		t.Fatal(err)
	}
	var made int
	queue := func(pack string, count int) []*fetchRow {
		t.Helper()
		change := &fetchChange{}
		for i := range count {
			made++
			row := &fetchRow{ref: newTypedBlock(t, fmt.Sprintf("block %d", made)).ref}
			row.key = append([]byte{kindFetchLocal}, row.ref.GetHash().GetHash()...)
			change.missed = append(change.missed, row)
			change.places = append(change.places, block_store_s3.BlockPlace{Pack: pack, Off: int64(i)})
		}
		if _, err := q.apply(ctx, change); err != nil {
			t.Fatal(err)
		}
		return change.missed
	}
	queue("a", 1)
	queue("b", 3)
	queue("c", 2)

	// take checks the packs of the next rows.
	take := func(limit int, want ...string) []*fetchRow {
		t.Helper()
		rows, err := q.takeRemote(ctx, limit)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, string(remoteRowPack(row.key)))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("took rows of packs %v, want %v", got, want)
		}
		return rows
	}
	take(2, "b", "b")
	first := take(4, "b", "b", "b", "c")

	// Finish the fullest pack, then fill the emptiest.
	if _, err := q.apply(ctx, &fetchChange{finished: first[:3]}); err != nil {
		t.Fatal(err)
	}
	queue("a", 2)
	take(10, "a", "a", "a", "c", "c")

	// Open the queue again.
	q = &fetchQueue{}
	if _, err := q.open(ctx, store, lineTyper{}); err != nil {
		t.Fatal(err)
	}
	take(10, "a", "a", "a", "c", "c")

	// Queue one row twice. Its pack counts two until a take reads it.
	twice := queue("b", 1)
	change := &fetchChange{missed: twice, places: []block_store_s3.BlockPlace{{Pack: "b"}}}
	if _, err := q.apply(ctx, change); err != nil {
		t.Fatal(err)
	}
	if q.packs["b"] != 2 {
		t.Fatalf("pack b counts %d rows, want 2", q.packs["b"])
	}
	rows := take(10, "a", "a", "a", "b", "c", "c")
	if q.packs["b"] != 1 {
		t.Fatalf("pack b counts %d rows, want 1", q.packs["b"])
	}

	// Empty the queue.
	if _, err := q.apply(ctx, &fetchChange{finished: rows}); err != nil {
		t.Fatal(err)
	}
	take(10)
	if len(q.packs) != 0 {
		t.Fatalf("an empty lane counts %v", q.packs)
	}
}

// TestFetchQueueResetEmptiesEveryKind resets a queue of more rows than one
// slice deletes, and checks that no row is left and rows beside it stay.
func TestFetchQueueResetEmptiesEveryKind(t *testing.T) {
	// Fill one kind past a slice and every other with one row.
	ctx := t.Context()
	store := store_kvtx_inmem.NewStore()
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	set := func(key string) {
		t.Helper()
		if err := tx.Set(ctx, []byte(key), []byte("row")); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2*fetchResetSlice + 1 {
		set(fmt.Sprintf("%c%08d", kindFetchSeen, i))
	}
	for _, kind := range []byte{kindFetchLocal, kindFetchRemote, kindFetchWaiting, kindFetchUndecoded, kindFetchHeld, kindFetchType} {
		set(string(kind) + "row")
	}
	set("zebra")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Reset it, and list what is left.
	q := &fetchQueue{store: store}
	if err := q.reset(ctx); err != nil {
		t.Fatal(err)
	}
	read, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Discard()
	var left []string
	if err := read.ScanPrefixKeys(ctx, nil, func(key []byte) error {
		left = append(left, string(key))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(left, []string{"zebra"}) {
		t.Fatalf("a reset left %v", left)
	}
}
