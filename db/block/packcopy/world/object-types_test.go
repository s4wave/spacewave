package packcopy_world

import (
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// TestLookupTypesFromTheirRoot checks that a typer that lists no objects gives
// each Object's root the type of its own World root, when the object was
// deleted and made again under another type, whether the lookups are batched
// or not, through saved types, and beside a listing of the head alone.
func TestLookupTypesFromTheirRoot(t *testing.T) {
	for name, format := range map[string]world_block.WorldFormat{
		"cayley_kv":  world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV,
		"node_graph": world_block.WorldFormat_WORLD_FORMAT_NODE_GRAPH,
	} {
		t.Run(name, func(t *testing.T) { testLookupTypes(t, format) })
	}
}

// testLookupTypes runs TestLookupTypesFromTheirRoot on a World in format.
func testLookupTypes(t *testing.T, format world_block.WorldFormat) {
	// Start an empty World without a change log, which would keep the deleted
	// objects reachable from the head under their old roots.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	btx, bcs := cursor.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(format, true), true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	cursor.SetRootRef(rootRef)
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ws := world.NewEngineWorldState(engine, true)

	// create makes an object of typeID whose root names its key.
	const first, second = "test/first", "test/second"
	create := func(key, typeID string) {
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			if typeID == second {
				bcs.SetBlock(&bucket.ObjectRef{BucketId: key}, true)
				return nil
			}
			_, err := blob.BuildBlobWithBytes(ctx, []byte(key), bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err == nil {
			err = world_types.SetObjectType(ctx, ws, key, typeID)
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	// Keep an earlier root, then make some of its objects again under the
	// other type.
	want := [2]map[string]string{{}, {}}
	for i := range 60 {
		key := "item-" + strconv.Itoa(i)
		create(key, first)
		want[1][key], want[0][key] = first, first
	}
	earlier := engine.GetRootRef()
	for i := range 20 {
		key := "item-" + strconv.Itoa(i*3)
		if _, err := ws.DeleteObject(ctx, key); err != nil {
			t.Fatal(err)
		}
		create(key, second)
		want[0][key] = second
	}
	heads := []*bucket.ObjectRef{engine.GetRootRef(), earlier}
	roots := RootTypes{
		first:  blob.NewBlobBlock,
		second: func() block.Block { return &bucket.ObjectRef{} },
	}

	// Save a listing of the head for one of the cases.
	listing := filepath.Join(t.TempDir(), "types.bin")
	if _, err := NewWithOptions(ctx, le, tb.Volume, heads, roots, &Options{ListingPath: listing}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		batched bool
		listing string
	}{{name: "alone"}, {name: "batched", batched: true}, {name: "listed", batched: true, listing: listing}} {
		t.Run(tc.name, func(t *testing.T) {
			src := &countingBatchSource{store: tb.Volume, fetches: make(map[string]int)}
			typer, err := NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{src}), heads, roots, &Options{Lookup: true, ListingPath: tc.listing})
			if err != nil {
				t.Fatal(err)
			}
			defer typer.Close()
			if n := src.singleCalls.Load() + src.batchCalls.Load(); n != 0 {
				t.Fatalf("opening the typer made %d reads, want 0", n)
			}

			// Walk each root apart, so both reach the objects they share.
			for i, head := range heads {
				got := objectRootTypes(t, typer, tb.Volume, head.GetRootRef(), tc.batched)
				for key, typeID := range want[i] {
					if want := reflect.TypeOf(roots[typeID]()); got[key] != want {
						t.Fatalf("root %d object %s typed %v, want %v", i, key, got[key], want)
					}
				}
			}
			if untyped := typer.Untyped()["object without a listed type"]; untyped != 0 {
				t.Fatalf("%d objects left without a type", untyped)
			}
		})
	}
}

// objectRootTypes walks the World at root through saved types and returns the
// Go type each Object's root gets, by object key.
func objectRootTypes(t *testing.T, typer *Typer, store block.StoreOps, root *block.BlockRef, batched bool) map[string]reflect.Type {
	// Read level by level, so each level's Objects can be prepared together.
	t.Helper()
	ctx := t.Context()
	out := make(map[string]reflect.Type)
	seen := make(map[string]struct{})
	level := []packcopy.TypedRef{{Ref: root, Type: typer.RootType(root)}}
	for len(level) != 0 {
		// Read the blocks, carrying each type through its saved form.
		blocks := make([]packcopy.TypedData, len(level))
		for i, n := range level {
			saved, err := typer.SaveType(n.Type)
			if err != nil {
				t.Fatal(err)
			}
			typ, ok, err := typer.LoadType(saved)
			if err != nil || !ok {
				t.Fatalf("load a type: %v, %v", ok, err)
			}
			data, found, err := store.GetBlock(ctx, n.Ref)
			if err != nil || !found {
				t.Fatalf("read %s: %v, %v", n.Ref.MarshalString(), found, err)
			}
			blocks[i] = packcopy.TypedData{Type: typ, Data: data}
		}
		if batched {
			if err := typer.Prepare(ctx, blocks); err != nil {
				t.Fatal(err)
			}
		}

		// Decode them, noting the type below each Object.
		var next []packcopy.TypedRef
		for i, b := range blocks {
			dec, ok, err := typer.Decode(ctx, b.Type, level[i].Ref, b.Data)
			if err != nil || !ok {
				t.Fatalf("decode %s, a %T: %v, %v; %v", level[i].Ref.MarshalString(), b.Type.(*nodeType).ctor(), ok, err, typer.Untyped())
			}
			for _, kid := range dec.Refs {
				if typer.Kind(b.Type) == KindObject {
					obj := &world_block.Object{}
					if err := obj.UnmarshalVT(b.Data); err != nil {
						t.Fatal(err)
					}
					if nt, ok := kid.Type.(*nodeType); ok {
						out[obj.GetKey()] = reflect.TypeOf(nt.ctor())
					}
				}
				key := kid.Ref.MarshalString()
				if _, ok := seen[key]; !ok && kid.Type != nil {
					seen[key] = struct{}{}
					next = append(next, kid)
				}
			}
		}
		level = next
	}
	return out
}
