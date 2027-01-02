package kvtx_prefixer

import (
	"testing"

	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestSizeCountsPrefix checks that a prefixed store counts its own keys and not
// the rest of the store below it.
func TestSizeCountsPrefix(t *testing.T) {
	// Store keys inside and beside the prefix.
	ctx := t.Context()
	store := store_kvtx_inmem.NewStore()
	wtx, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer wtx.Discard()
	for _, key := range []string{"a/1", "b/1", "b/2", "c/1"} {
		if err := wtx.Set(ctx, []byte(key), []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Each prefix counts its own keys.
	for prefix, want := range map[string]uint64{"b/": 2, "d/": 0} {
		tx, err := NewPrefixer(store, []byte(prefix)).NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if size, err := tx.Size(ctx); err != nil || size != want {
			t.Fatalf("prefix %q holds %d keys, %v, want %d", prefix, size, err, want)
		}
	}
}
