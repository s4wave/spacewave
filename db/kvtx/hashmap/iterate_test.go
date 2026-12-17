package hashmap

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
)

// countingMap counts the keys the hashmap hands out, to show iterators stream.
type countingMap struct {
	*BTreeMap[[]byte]
	// collected counts IteratePrefix calls, which visit every key in the prefix.
	collected int
	// visited counts keys delivered by ordered scans.
	visited int
}

// IteratePrefix counts the unordered scan and forwards it.
func (c *countingMap) IteratePrefix(ctx context.Context, prefix []byte, cb func(ctx context.Context, key []byte, value []byte) error) error {
	c.collected++
	return c.BTreeMap.IteratePrefix(ctx, prefix, cb)
}

// ScanPrefixKeysOrdered counts the keys the ordered scan delivers.
func (c *countingMap) ScanPrefixKeysOrdered(ctx context.Context, prefix, from []byte, reverse bool, cb func(key []byte) (bool, error)) error {
	return c.BTreeMap.ScanPrefixKeysOrdered(ctx, prefix, from, reverse, func(key []byte) (bool, error) {
		c.visited++
		return cb(key)
	})
}

// TestIterateStreamsWithoutCollectingPrefix checks an iterator over a large
// prefix reads a bounded number of keys to reach the first ones, in both
// directions, instead of collecting every key under the prefix.
func TestIterateStreamsWithoutCollectingPrefix(t *testing.T) {
	// Fill a hashmap store with many keys under the prefix plus other keys.
	ctx := t.Context()
	cm := &countingMap{BTreeMap: NewBTreeMap[[]byte]()}
	for i := range 5000 {
		_ = cm.Set(ctx, fmt.Appendf(nil, "p/%05d", i), []byte("v"))
	}
	_ = cm.Set(ctx, []byte("a"), []byte("v"))
	_ = cm.Set(ctx, []byte("z"), []byte("v"))
	tx, err := NewHashmapKvtx(cm).NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read the first three keys of each direction.
	for _, reverse := range []bool{false, true} {
		cm.visited = 0
		it := tx.Iterate(ctx, []byte("p/"), true, reverse)
		var got []string
		for it.Next() && len(got) < 3 {
			got = append(got, string(it.Key()))
		}
		it.Close()

		// Verify the keys, and that the scan never touched the whole prefix.
		want := []string{"p/00000", "p/00001", "p/00002"}
		if reverse {
			want = []string{"p/04999", "p/04998", "p/04997"}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("reverse=%v: keys = %v, want %v", reverse, got, want)
		}
		if cm.visited > 20 {
			t.Fatalf("reverse=%v: iterator read %d keys for 3 results, want a bounded number", reverse, cm.visited)
		}
		if cm.collected != 0 {
			t.Fatalf("reverse=%v: iterator scanned the prefix %d times, want 0", reverse, cm.collected)
		}
	}
}

// TestIterateMatchesModel checks forward, reverse and seeking iteration over a
// transaction with pending writes and deletes against a sorted model.
func TestIterateMatchesModel(t *testing.T) {
	ctx := t.Context()
	rng := rand.New(rand.NewSource(1))
	keyOf := func() []byte {
		return fmt.Appendf(nil, "%c/%03d", "abc"[rng.Intn(3)], rng.Intn(60))
	}

	for trial := range 20 {
		// Commit a base set of keys through the store.
		store := NewHashmapKvtx(NewHashmap[[]byte]())
		model := map[string][]byte{}
		base, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for range 80 {
			k := keyOf()
			v := []byte("base")
			if err := base.Set(ctx, k, v); err != nil {
				t.Fatal(err)
			}
			model[string(k)] = v
		}
		if err := base.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// Apply pending writes and deletes in a new transaction.
		tx, err := store.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for range 60 {
			k := keyOf()
			if rng.Intn(2) == 0 {
				v := fmt.Appendf(nil, "tx%d", rng.Intn(1000))
				if err := tx.Set(ctx, k, v); err != nil {
					t.Fatal(err)
				}
				model[string(k)] = v
			} else {
				if err := tx.Delete(ctx, k); err != nil {
					t.Fatal(err)
				}
				delete(model, string(k))
			}
		}

		// Compare every prefix and direction with the sorted model.
		for _, prefix := range []string{"", "a/", "b/", "c/0", "d/"} {
			var want []string
			for k := range model {
				if len(prefix) == 0 || bytes.HasPrefix([]byte(k), []byte(prefix)) {
					want = append(want, k)
				}
			}
			sort.Strings(want)
			for _, reverse := range []bool{false, true} {
				wantDir := slices.Clone(want)
				if reverse {
					slices.Reverse(wantDir)
				}
				if got := collectIter(t, tx.Iterate(ctx, []byte(prefix), true, reverse), model); !slices.Equal(got, wantDir) {
					t.Fatalf("trial %d prefix %q reverse=%v: got %v, want %v", trial, prefix, reverse, got, wantDir)
				}
				checkSeeks(t, tx, prefix, reverse, want, model)
			}
		}
		tx.Discard()
	}
}

// collectIter reads every key of it, checking each value against the model.
func collectIter(t *testing.T, it kvtx.Iterator, model map[string][]byte) []string {
	t.Helper()
	defer it.Close()
	var keys []string
	for it.Next() {
		k := string(it.Key())
		v, err := it.Value()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(v, model[k]) {
			t.Fatalf("key %q value = %q, want %q", k, v, model[k])
		}
		keys = append(keys, k)
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

// checkSeeks seeks to probe keys and checks the landing key against the sorted
// model keys, then walks on from it.
func checkSeeks(t *testing.T, tx kvtx.Tx, prefix string, reverse bool, sorted []string, model map[string][]byte) {
	t.Helper()
	probes := []string{"", "a/000", "a/030", "b/031", "c/059", "c/999", "0", "~", "a/", "b/0"}
	for _, probe := range probes {
		it := tx.Iterate(t.Context(), []byte(prefix), true, reverse)

		// Find the expected landing key: the first key >= probe, or <= if reverse.
		var want string
		var found bool
		switch {
		case probe == "" && !reverse && len(sorted) != 0:
			want, found = sorted[0], true
		case probe == "" && reverse && len(sorted) != 0:
			want, found = sorted[len(sorted)-1], true
		case probe != "" && !reverse:
			if i, _ := slices.BinarySearch(sorted, probe); i < len(sorted) {
				want, found = sorted[i], true
			}
		case probe != "" && reverse:
			i, ok := slices.BinarySearch(sorted, probe)
			if ok {
				want, found = sorted[i], true
			} else if i > 0 {
				want, found = sorted[i-1], true
			}
		}

		// Verify the seek lands on the expected key and Next continues from it.
		var seekKey []byte
		if probe != "" {
			seekKey = []byte(probe)
		}
		if err := it.Seek(seekKey); err != nil {
			t.Fatal(err)
		}
		if it.Valid() != found {
			t.Fatalf("prefix %q reverse=%v seek %q: valid = %v, want %v", prefix, reverse, probe, it.Valid(), found)
		}
		if found {
			if string(it.Key()) != want {
				t.Fatalf("prefix %q reverse=%v seek %q: key = %q, want %q", prefix, reverse, probe, it.Key(), want)
			}
			idx := slices.Index(sorted, want)
			var next string
			var hasNext bool
			if !reverse && idx+1 < len(sorted) {
				next, hasNext = sorted[idx+1], true
			} else if reverse && idx > 0 {
				next, hasNext = sorted[idx-1], true
			}
			if it.Next() != hasNext || (hasNext && string(it.Key()) != next) {
				t.Fatalf("prefix %q reverse=%v seek %q: Next did not continue to %q", prefix, reverse, probe, next)
			}
		}
		it.Close()
	}
}
