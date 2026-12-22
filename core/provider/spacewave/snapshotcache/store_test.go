package snapshotcache

import (
	"context"
	"errors"
	"testing"
)

// TestStoreFetchesOncePerInvalidation proves a key is fetched on its first read
// and after each invalidation, and never in between.
func TestStoreFetchesOncePerInvalidation(t *testing.T) {
	// Count the fetches of each key.
	calls := make(map[string]int)
	store := NewStore(nil, func(_ context.Context, key string) (*int, error) {
		calls[key]++
		n := calls[key]
		return &n, nil
	})
	want := func(key string, n int) {
		t.Helper()
		for range 2 {
			got, err := store.Get(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			if *got != n {
				t.Fatalf("%s = fetch %d, want %d", key, *got, n)
			}
		}
	}

	// Invalidate one key, then all of them.
	want("a", 1)
	want("b", 1)
	store.Invalidate("a")
	want("a", 2)
	want("b", 1)
	store.InvalidateAll()
	want("a", 3)
	want("b", 2)
}

// TestStoreReturnsFetchError proves a failed fetch reaches the caller.
func TestStoreReturnsFetchError(t *testing.T) {
	want := errors.New("refused")
	store := NewStore(nil, func(context.Context, string) (*int, error) { return nil, want })
	if _, err := store.Get(t.Context(), "a"); !errors.Is(err, want) {
		t.Fatalf("Get error = %v, want %v", err, want)
	}
}
