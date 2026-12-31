package git_block

import (
	"crypto/rand"
	"runtime"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/idxfile"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestStoreOpenLeavesPackDataUnread checks that finding an object reads the
// data of the pack that holds it and of no other pack, in the first Store to
// open a repository and in a later one.
func TestStoreOpenLeavesPackDataUnread(t *testing.T) {
	// Commit packs whose incompressible payload sits in the metadata block.
	const packs, payloadSize = 12, 256 << 10
	ctx, oc, store := newPackfileTestStore(t)
	var hashes []plumbing.Hash
	var payloads [][]byte
	for range packs {
		payload := make([]byte, payloadSize)
		if _, err := rand.Read(payload); err != nil {
			t.Fatal(err)
		}
		pack, h := buildTestPackfile(t, payload)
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
		hashes, payloads = append(hashes, h), append(payloads, payload)
	}
	if err := store.Commit(); err != nil {
		t.Fatal(err)
	}
	oc.SetRootRef(store.GetRef())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Open the repository twice: the first pass may decode every index, and the
	// second finds them all in the shared cache.
	missing := plumbing.NewHash("1111111111111111111111111111111111111111")
	for pass, name := range []string{"first", "second"} {
		// Probe every index through a Store of its own.
		btx, bcs := oc.BuildTransaction(nil)
		reopened, err := NewStore(ctx, btx, bcs, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := reopened.HasEncodedObject(missing); err != plumbing.ErrObjectNotFound {
			t.Fatalf("%s: missing object presence: %v", name, err)
		}
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s open allocated %d KiB for %d packs", name, allocated>>10, packs)
		if pass == 1 && allocated > packs*payloadSize/8 {
			t.Fatalf("%s: probing %d indexes allocated %d bytes", name, packs, allocated)
		}

		// Read one object, then count the packs the Store holds in memory.
		obj, err := reopened.EncodedObject(plumbing.BlobObject, hashes[3])
		if err != nil {
			t.Fatal(err)
		}
		assertObjectData(t, obj, payloads[3])
		var loaded int
		for _, entry := range reopened.packCache {
			if blk, _ := entry.metaCursor.GetBlock(); blk != nil {
				loaded++
			}
		}
		if len(reopened.packCache) != packs || loaded != 1 {
			t.Fatalf("%s: %d of %d packs loaded, want 1 of %d", name, loaded, len(reopened.packCache), packs)
		}

		// Read every pack, which must still resolve through its own cursor.
		for i, h := range hashes {
			obj, err := reopened.EncodedObject(plumbing.BlobObject, h)
			if err != nil {
				t.Fatal(err)
			}
			assertObjectData(t, obj, payloads[i])
		}
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPackIndexCacheBound checks that the cache drops the least recently used
// index first, and that a returned index keeps its resolved offsets to itself.
func TestPackIndexCacheBound(t *testing.T) {
	// Fill a cache that has room for two one-object indexes.
	newIndex := func(b byte) (block.RefKey, plumbing.Hash, *idxfile.MemoryIndex) {
		digest := make([]byte, 32)
		digest[0] = b
		ref := &block.BlockRef{Hash: hash.NewHash(hash.HashType_HashType_BLAKE3, digest)}
		var name plumbing.Hash
		_, _ = name.Write([]byte{b})
		writer := &idxfile.Writer{}
		writer.Add(name, 12, 1)
		if err := writer.OnFooter(name); err != nil {
			t.Fatal(err)
		}
		idx, err := writer.Index()
		if err != nil {
			t.Fatal(err)
		}
		return ref.Key(), name, idx
	}
	keyA, nameA, idxA := newIndex(1)
	keyB, _, idxB := newIndex(2)
	keyC, _, idxC := newIndex(3)
	cache := newPackIndexCache(2 * packIndexSize(idxA))
	cache.put(keyA, idxA)
	cache.put(keyB, idxB)

	// Use the first index, so the third displaces the second.
	first := cache.get(keyA)
	if offset, err := first.FindOffset(nameA); err != nil || offset != 12 {
		t.Fatalf("offset = %d, %v, want 12", offset, err)
	}
	cache.put(keyC, idxC)
	if cache.get(keyA) == nil || cache.get(keyB) != nil || cache.get(keyC) == nil {
		t.Fatal("the least recently used index was not the one dropped")
	}
	if cache.size > cache.limit || len(cache.entries) != 2 || cache.recent.Len() != 2 {
		t.Fatalf("cache holds %d bytes in %d entries, limit %d", cache.size, len(cache.entries), cache.limit)
	}

	// Two callers must not share the map that FindOffset writes.
	if second := cache.get(keyA); second == first {
		t.Fatal("two Stores received the same index")
	}

	// An index larger than the cache leaves the others in place.
	tiny := newPackIndexCache(1)
	tiny.put(keyA, idxA)
	if tiny.get(keyA) != nil || tiny.size != 0 {
		t.Fatal("the cache kept an index past its limit")
	}
}
