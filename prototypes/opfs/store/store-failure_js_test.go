//go:build js && wasm

package store

import (
	"testing"
)

func TestOPFSStoreReportsStorageFailures(t *testing.T) {
	// Store one key, then fail each storage call a read or a delete makes.
	storage := useMemoryStorage(t)
	s, cleanup := setupTestStore(t)
	defer cleanup()
	tx := newTx(s, true)
	if err := tx.Set(t.Context(), []byte("key"), []byte("value")); err != nil {
		t.Fatal(err)
	}

	// A failed lookup is an error, not a missing key.
	for _, method := range []string{"getDirectoryHandle", "getFileHandle"} {
		storage.Set("failMethod", method)
		if _, found, err := tx.Get(t.Context(), []byte("key")); err == nil {
			t.Errorf("get with %s failing: found = %t without an error", method, found)
		}
		if found, err := tx.Exists(t.Context(), []byte("key")); err == nil {
			t.Errorf("exists with %s failing: found = %t without an error", method, found)
		}
		if err := tx.Delete(t.Context(), []byte("key")); err == nil {
			t.Errorf("delete with %s failing reported success", method)
		}
	}

	// A failed removal keeps the key's space counted.
	storage.Set("failMethod", "removeEntry")
	if err := tx.Delete(t.Context(), []byte("key")); err == nil {
		t.Error("delete with removeEntry failing reported success")
	}
	if got := s.GetStorageTally(); got != 5 {
		t.Errorf("tally after a failed delete = %d, want 5", got)
	}
}

func TestOPFSStoreDeletesMissingKey(t *testing.T) {
	// Keep another key in the store, so only the deleted one is missing.
	useMemoryStorage(t)
	s, cleanup := setupTestStore(t)
	defer cleanup()
	tx := newTx(s, true)
	if err := tx.Set(t.Context(), []byte("key"), []byte("value")); err != nil {
		t.Fatal(err)
	}

	// Deleting a key that is not set succeeds and frees nothing.
	if err := tx.Delete(t.Context(), []byte("other")); err != nil {
		t.Fatalf("delete missing key: %v", err)
	}
	if got := s.GetStorageTally(); got != 5 {
		t.Fatalf("tally = %d, want 5", got)
	}
}

func TestOPFSStoreSeeksInIterationOrder(t *testing.T) {
	// Store three keys with a gap to seek into.
	useMemoryStorage(t)
	s, cleanup := setupTestStore(t)
	defer cleanup()
	tx := newTx(s, true)
	for _, key := range []string{"a", "c", "e"} {
		if err := tx.Set(t.Context(), []byte(key), []byte(key)); err != nil {
			t.Fatal(err)
		}
	}

	// Seek in both directions, including past the last entry of each.
	for _, tt := range []struct {
		seek    string
		reverse bool
		want    string
	}{
		{"", false, "a"}, {"c", false, "c"}, {"d", false, "e"}, {"f", false, ""},
		{"", true, "e"}, {"c", true, "c"}, {"d", true, "c"}, {"Z", true, ""},
	} {
		it := tx.Iterate(t.Context(), nil, true, tt.reverse)
		if err := it.Seek([]byte(tt.seek)); err != nil {
			t.Fatal(err)
		}
		if got := string(it.Key()); got != tt.want {
			t.Errorf("seek %q with reverse = %t reached %q, want %q", tt.seek, tt.reverse, got, tt.want)
		}
		it.Close()
	}
}
