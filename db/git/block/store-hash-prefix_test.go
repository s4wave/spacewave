package git_block

import (
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
)

// TestStoreHashesWithPrefix checks prefix lookups over loose and packed
// objects, before and after the bulk-written objects reach the object tree.
func TestStoreHashesWithPrefix(t *testing.T) {
	// Store one loose object, one packed object and one that is both.
	_, _, store := newPackfileTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	put := func(data string) plumbing.Hash {
		// Encode the data as a blob.
		t.Helper()
		obj := &plumbing.MemoryObject{}
		obj.SetType(plumbing.BlobObject)
		if _, err := obj.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}

		// Store it as a loose object.
		hash, err := store.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	putPack := func(data string) plumbing.Hash {
		// Write a pack that holds only the data.
		t.Helper()
		pack, hash := buildTestPackfile(t, []byte(data))
		writer, err := store.PackfileWriter()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(pack); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	packed, both := putPack("packed"), putPack("both")
	loose := put("loose")
	put("both")

	// Look up each object by a short prefix and list every object once.
	check := func(stage string) {
		// Each four-byte prefix finds its one object.
		t.Helper()
		for name, want := range map[string]plumbing.Hash{"loose": loose, "packed": packed, "both": both} {
			got, err := store.HashesWithPrefix(want.Bytes()[:4])
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("%s: %s: got %v, want [%v]", stage, name, got, want)
			}
		}

		// An empty prefix lists every object once, and an absent one nothing.
		all, err := store.HashesWithPrefix(nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 3 {
			t.Fatalf("%s: listed %d hashes, want 3", stage, len(all))
		}
		if got, err := store.HashesWithPrefix([]byte{1, 2, 3, 4}); err != nil || len(got) != 0 {
			t.Fatalf("%s: absent prefix returned %v, %v", stage, got, err)
		}
	}
	check("pending")
	if err := store.Commit(); err != nil {
		t.Fatal(err)
	}
	check("committed")
}
