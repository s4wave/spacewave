package block_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestBlockRefIdentityIgnoresTransformID checks that a ref's identity is its
// hash alone: every comparison and key agrees for a marked and an unmarked ref.
func TestBlockRefIdentityIgnoresTransformID(t *testing.T) {
	// Build an unmarked ref, a marked ref to the same block, and another block.
	ref, err := block.BuildBlockRef([]byte("identity"), nil)
	if err != nil {
		t.Fatal(err)
	}
	marked := block.WithTransformID(ref, 7)
	if marked.GetTransformId() != 7 || ref.GetTransformId() != 0 {
		t.Fatalf("marked id %d, unmarked id %d", marked.GetTransformId(), ref.GetTransformId())
	}
	other, err := block.BuildBlockRef([]byte("other"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// The marked ref equals the unmarked one and still differs from another.
	if !ref.EqualsRef(marked) || !marked.EqualsRef(ref) {
		t.Fatal("EqualsRef distinguishes a marked ref from its unmarked ref")
	}
	if marked.EqualsRef(block.WithTransformID(other, 7)) {
		t.Fatal("EqualsRef matched two blocks under one transform id")
	}
	if ref.LessThan(marked) || marked.LessThan(ref) {
		t.Fatal("LessThan orders a marked ref apart from its unmarked ref")
	}

	// Every key form of the marked ref is the key of the unmarked ref.
	key, err := ref.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	markedKey, err := marked.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, markedKey) {
		t.Fatalf("MarshalKey differs: %x vs %x", key, markedKey)
	}
	if ref.MapKey() != marked.MapKey() || ref.MapKey() != string(key) {
		t.Fatal("MapKey carries the transform id")
	}
	if ref.MarshalString() != marked.MarshalString() {
		t.Fatal("MarshalString carries the transform id")
	}

	// The identity ref of a marked ref is the unmarked ref on the wire.
	wire, err := ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	identWire, err := block.IdentityRef(marked).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wire, identWire) || !bytes.Equal(wire, key) {
		t.Fatalf("identity wire %x, unmarked wire %x, key %x", identWire, wire, key)
	}
}

// TestBlockRefUnmarkedWireUnchanged checks that a ref without a transform id
// keeps its wire bytes, and that the id survives the wire forms that carry it.
func TestBlockRefUnmarkedWireUnchanged(t *testing.T) {
	// Encode an unmarked ref beside a ref that holds only the same hash.
	ref, err := block.BuildBlockRef([]byte("wire"), nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := ref.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	hashWire, err := ref.GetHash().MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// The unmarked ref is field 1 holding the hash, and nothing after it.
	want := append([]byte{0x0a, byte(len(hashWire))}, hashWire...)
	if !bytes.Equal(wire, want) {
		t.Fatalf("unmarked wire %x, want %x", wire, want)
	}
	if ref.MarshalWireString() != ref.MarshalString() {
		t.Fatal("wire string of an unmarked ref differs from its key string")
	}

	// A marked ref appends its id and reads back through the wire string.
	marked := block.WithTransformID(ref, 3)
	markedWire, err := marked.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(markedWire, append(bytes.Clone(wire), 0x10, 0x03)) {
		t.Fatalf("marked wire %x", markedWire)
	}
	back, err := block.UnmarshalBlockRefB58(marked.MarshalWireString())
	if err != nil {
		t.Fatal(err)
	}
	if back.GetTransformId() != 3 || !back.EqualsRef(ref) {
		t.Fatalf("wire string round trip lost the ref: id %d", back.GetTransformId())
	}
}

// TestStoreKeysIgnoreTransformID checks that the stores find one block through
// a marked and an unmarked ref, pending and flushed.
func TestStoreKeysIgnoreTransformID(t *testing.T) {
	// Buffer one block in a pending store over a mock store.
	ctx := context.Background()
	inner := block_mock.NewMockStore(0)
	pending := block.NewPendingStore(inner, 1<<20)
	data := []byte("stored once")
	ref, _, err := pending.PutBlock(ctx, data, &block.PutOpts{RefsKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	marked := block.WithTransformID(ref, 9)

	// Read the pending block through both refs.
	readBoth := func(store block.StoreOps, name string) {
		for _, r := range []*block.BlockRef{ref, marked} {
			got, found, err := store.GetBlock(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if !found || !bytes.Equal(got, data) {
				t.Fatalf("%s: ref with id %d found %v", name, r.GetTransformId(), found)
			}
			exists, err := store.GetBlockExists(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			if !exists {
				t.Fatalf("%s: ref with id %d does not exist", name, r.GetTransformId())
			}
		}
	}
	readBoth(pending, "pending")

	// Flush under the marked root, then read the inner store through both refs.
	release, unavailable, absent, err := pending.Flush(ctx, []*block.BlockRef{marked})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if len(unavailable) != 0 || len(absent) != 0 {
		t.Fatalf("flush left %d unavailable and %d absent roots", len(unavailable), len(absent))
	}
	readBoth(inner, "inner")
	readBoth(pending, "flushed")
}
