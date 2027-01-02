package viewcache

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	world_testbed "github.com/s4wave/spacewave/testbed"
)

// checkedType is the type the edge check tests list.
const checkedType = "test/checked"

// typedObject returns the key of the i-th object of checkedType.
func typedObject(i int) string {
	return fmt.Sprintf("checked/%06d", i)
}

// typeEdge returns the edge that gives key the type checkedType.
func typeEdge(key string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(key, world_types.TypePred.String(), world_types.BuildTypeObjectKey(checkedType), "")
}

// typedWorld returns the engine of a World with n objects of checkedType.
func typedWorld(tb testing.TB, n int) world.Engine {
	// Start a real World with the production changelog.
	tb.Helper()
	bed, err := world_testbed.Default(tb.Context(), world_testbed.WithChangelog())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(bed.Release)

	// Create the type and its objects in one commit.
	editWorld(tb, bed.Engine, func(ctx context.Context, tx world.Tx) error {
		if err := world_types.EnsureTypeExists(ctx, tx, checkedType); err != nil {
			return err
		}
		for i := range n {
			obj, err := tx.CreateObject(ctx, typedObject(i), nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if err := tx.SetGraphQuad(ctx, typeEdge(typedObject(i))); err != nil {
				return err
			}
		}
		return nil
	})
	return bed.Engine
}

// editWorld commits the writes of edit.
func editWorld(tb testing.TB, engine world.Engine, edit func(context.Context, world.Tx) error) {
	// Open a write.
	tb.Helper()
	ctx := tb.Context()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Discard()

	// Edit the World and commit.
	if err := edit(ctx, tx); err != nil {
		tb.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		tb.Fatal(err)
	}
}

// TestPatchTypedKeys patches a type's listing past one commit that untypes,
// deletes, creates and rewrites objects at both ends and in the middle of the
// listing, and compares it with a full listing.
func TestPatchTypedKeys(t *testing.T) {
	// List the objects, then keep a copy to check the listing stays as it is.
	engine := typedWorld(t, 20)
	ctx := t.Context()
	list := func(ws world.WorldState) []string {
		t.Helper()
		keys, err := objectsWithType(ctx, ws, checkedType)
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	old, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Discard()
	before := list(old)
	kept := slices.Clone(before)

	// Untype the first, delete one in the middle and the last, and type new
	// objects before, between and after the rest.
	created := []string{"a-first", typedObject(7) + "-next", "z-last"}
	editWorld(t, engine, func(ctx context.Context, tx world.Tx) error {
		if err := tx.DeleteGraphQuad(ctx, typeEdge(typedObject(0))); err != nil {
			return err
		}
		for _, i := range []int{10, 19} {
			if _, err := tx.DeleteObject(ctx, typedObject(i)); err != nil {
				return err
			}
		}
		for _, key := range created {
			obj, err := tx.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if err := tx.SetGraphQuad(ctx, typeEdge(key)); err != nil {
				return err
			}
		}
		return nil
	})

	// Name every edited object, one the commit left alone, and a type edge an
	// object of the change no longer has.
	changes := &world.ChangeSet{
		Keys:  []string{typedObject(3), typedObject(10), typedObject(19)},
		Quads: []world.GraphQuad{typeEdge(typedObject(0)), typeEdge("never-typed")},
	}
	for _, key := range created {
		changes.Quads = append(changes.Quads, typeEdge(key))
	}

	// The patched listing must match a full one and leave the old one alone.
	now, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer now.Discard()
	got, err := patchTypedKeys(ctx, now, checkedType, before, changes)
	if err != nil {
		t.Fatal(err)
	}
	if want := list(now); !slices.Equal(got, want) || len(want) != 20 {
		t.Fatalf("patched to %v, want %v", got, want)
	}
	if !slices.Equal(before, kept) {
		t.Fatalf("the patch changed the listing it started from to %v", before)
	}
}

// BenchmarkCheckChangedEdges brings the listing of a type of 4096 objects, and
// a key index of the same edges, past a change to some of the objects.
func BenchmarkCheckChangedEdges(b *testing.B) {
	// Open a World with the objects at its current revision.
	const objects = 4096
	engine := typedWorld(b, objects)
	ctx := b.Context()
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Discard()
	keys, err := objectsWithType(ctx, tx, checkedType)
	if err != nil {
		b.Fatal(err)
	}
	seqno, err := tx.GetSeqno(ctx)
	if err != nil {
		b.Fatal(err)
	}

	for _, changed := range []int{1, 64, 1024} {
		// Change the type edges of objects spread over the listing.
		changes := &world.ChangeSet{}
		stale := slices.Clone(keys)
		for i := range changed {
			key := typedObject(i * (objects / changed))
			changes.Quads = append(changes.Quads, typeEdge(key))
			pos, _ := slices.BinarySearch(stale, key)
			stale = slices.Delete(stale, pos, pos+1)
		}

		// Patch the sorted listing, which lacks the changed objects.
		b.Run(fmt.Sprintf("listing/changed=%d", changed), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				next, err := patchTypedKeys(ctx, tx, checkedType, stale, changes)
				if err != nil {
					b.Fatal(err)
				}
				if len(next) != objects {
					b.Fatalf("listed %d objects, want %d", len(next), objects)
				}
			}
		})

		// Patch the key index, which holds every object.
		b.Run(fmt.Sprintf("index/changed=%d", changed), func(b *testing.B) {
			cache := &Cache{engine: engine, history: []cacheAdvance{{from: seqno - 1, through: seqno, changes: changes}}}
			cache.seqno.Store(seqno)
			held := make(map[string]struct{}, objects)
			for _, key := range stale {
				held[key] = struct{}{}
			}
			b.ReportAllocs()
			for b.Loop() {
				index := &KeyIndex{c: cache, filter: world.NewGraphQuad("", typeEdge("x").GetPredicate(), "", ""), first: make(chan struct{})} //nolint:quadscan // the pass matches changed edges with it and never lists it.
				index.publish(held, seqno-1)
				if err := index.pass(ctx); err != nil {
					b.Fatal(err)
				}
				if n := len(index.set.Load().keys); n != objects {
					b.Fatalf("indexed %d objects, want %d", n, objects)
				}
			}
		})
	}
}

// TestTypedKeysAheadOfCache lists a type in a snapshot newer than the cache, as
// the refresh of a facet does, and checks that the listing holds the object
// typed in between, then and after the cache catches up.
func TestTypedKeysAheadOfCache(t *testing.T) {
	// List at the first revision, which the cache has reached.
	engine := typedWorld(t, 3)
	ctx := t.Context()
	cache := &Cache{engine: engine}
	reader := cache.TypedKeys(checkedType)
	list := func(advance bool) []string {
		t.Helper()
		tx, err := engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if advance {
			seqno, err := tx.GetSeqno(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := cache.Advance(ctx, seqno); err != nil {
				t.Fatal(err)
			}
		}
		keys, err := reader(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	want := list(true)
	if len(want) != 3 {
		t.Fatalf("first listing = %v, want 3 objects", want)
	}

	// Type one more object.
	added := typedObject(3)
	editWorld(t, engine, func(ctx context.Context, tx world.Tx) error {
		obj, err := tx.CreateObject(ctx, added, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return tx.SetGraphQuad(ctx, typeEdge(added))
	})
	want = append(want, added)

	// List it before and after the cache reaches its revision.
	for _, advance := range []bool{false, true} {
		if got := list(advance); !slices.Equal(got, want) {
			t.Errorf("listing with the cache advanced %v = %v, want %v", advance, got, want)
		}
	}
}
