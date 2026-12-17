//go:build !js

package store_kvtx_sqlite

import (
	"context"
	"slices"
	"testing"
)

// TestSQLiteFamilyFlows checks that a store counts the value bytes each
// committed write adds and frees per key family: an insert adds its value, a
// replace frees the old one, a delete frees it, a key outside every family
// counts as other, and a discarded transaction counts nothing.
func TestSQLiteFamilyFlows(t *testing.T) {
	// Open a store with two families.
	ctx := context.Background()
	db, err := OpenWithPragmas(ctx, newTempDBPath(t, "hydra-test-sqlite-flows-*.sqlite"), "test_flows", Pragmas{
		Families: [][]byte{[]byte("b/"), []byte("l/")},
	})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Insert, replace and delete in committed transactions, and write in a
	// discarded one.
	write := func(commit bool, fn func(set func(k, v string), del func(k string))) {
		// Run fn in one write transaction and commit or discard it.
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err.Error())
		}
		defer tx.Discard()
		fn(func(k, v string) {
			if err := tx.Set(ctx, []byte(k), []byte(v)); err != nil {
				t.Fatal(err.Error())
			}
		}, func(k string) {
			if err := tx.Delete(ctx, []byte(k)); err != nil {
				t.Fatal(err.Error())
			}
		})
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	write(true, func(set func(k, v string), _ func(string)) {
		set("b/1", "aaaa")
		set("l/1", "xx")
		set("z", "q")
	})
	write(true, func(set func(k, v string), del func(string)) {
		set("b/1", "aaaaaa")
		del("l/1")
		del("l/absent")
	})
	write(false, func(set func(k, v string), del func(string)) {
		set("b/2", "discarded")
		del("b/1")
	})

	// Read the counts: b/ wrote 4 then 6 and freed 4, l/ wrote 2 and freed
	// 2, other wrote 1.
	want := []Flow{{Written: 10, Freed: 4}, {Written: 2, Freed: 2}, {Written: 1}}
	fs, ok := db.(FlowStore)
	if !ok {
		t.Fatalf("%T does not count flows", db)
	}
	if got := fs.Flows(); !slices.Equal(got, want) {
		t.Fatalf("flows = %+v, want %+v", got, want)
	}
}
