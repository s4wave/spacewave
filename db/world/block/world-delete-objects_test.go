package world_block

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// deleteObjectsWalk is everything a World holds that a delete can change.
type deleteObjectsWalk struct {
	// objects are the object keys in key order.
	objects []string
	// quads are the graph quads in a stable order.
	quads []string
	// types are the per-type object counts.
	types []string
	// seqno is the World sequence number.
	seqno uint64
}

// TestDeleteObjectsMatchesScalar checks DeleteObjects removes exactly the
// objects and quads DeleteObject on each distinct key in ascending order
// removes, and commits the byte-identical World, with absent, repeated and
// unsorted keys.
func TestDeleteObjectsMatchesScalar(t *testing.T) {
	// Open an empty writable World.
	ctx := t.Context()
	ws, ocs, cleanup := newTestWorld(t, ctx)
	defer cleanup()

	// Create the objects and type some of them.
	for _, key := range []string{"obj/a", "obj/b", "obj/c", "obj/d", "obj/e", "keep/x", "keep/y"} {
		createTestObject(t, ctx, ws, key)
	}
	for key, typeID := range map[string]string{"obj/a": "t/one", "obj/b": "t/one", "keep/x": "t/one", "obj/c": "t/two"} {
		if err := world_types.SetObjectType(ctx, ws, key, typeID); err != nil {
			t.Fatal(err)
		}
	}

	// Link the objects with plain, looping, labeled and dangling quads.
	quads := []world.GraphQuad{
		world.NewGraphQuadWithKeys("obj/a", "<next>", "obj/b", ""),
		world.NewGraphQuadWithKeys("obj/b", "<next>", "obj/c", ""),
		world.NewGraphQuadWithKeys("obj/c", "<next>", "obj/a", ""),
		world.NewGraphQuadWithKeys("obj/a", "<self>", "obj/a", ""),
		world.NewGraphQuadWithKeys("obj/d", "<ref>", "keep/x", ""),
		world.NewGraphQuadWithKeys("keep/x", "<ref>", "obj/d", ""),
		world.NewGraphQuadWithKeys("obj/a", "<ref>", "ghost/z", ""),
		world.NewGraphQuadWithKeys("obj/a", "<tag>", "obj/e", "l1"),
		world.NewGraphQuadWithKeys("obj/a", "<tag>", "obj/e", "l2"),
		world.NewGraphQuadWithKeys("keep/x", "<ref>", "keep/y", ""),
	}
	for _, q := range quads {
		if err := ws.SetGraphQuad(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	// Commit the seed and keep its root as the shared base.
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	base := ws.GetRootRef().Clone()

	// Delete the batch both ways from the same committed root.
	keys := []string{"obj/c", "missing/1", "obj/a", "obj/c", "obj/e", "obj/b", "obj/d", "missing/0"}
	scalarRoot, scalarWalk := deleteObjectsBranch(t, ctx, ocs, base, nil, func(ws *WorldState) {
		for _, key := range world.SortDeleteObjectKeys(keys) {
			if _, err := ws.DeleteObject(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
	})
	var deleted []bool
	batchRoot, batchWalk := deleteObjectsBranch(t, ctx, ocs, base, nil, func(ws *WorldState) {
		var err error
		deleted, err = ws.DeleteObjects(ctx, keys)
		if err != nil {
			t.Fatal(err)
		}
	})

	// Require one flag per key, set at the first occurrence of each object.
	want := []bool{true, false, true, false, true, true, true, false}
	if !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %v, want %v", deleted, want)
	}

	// Require the same World and the expected survivors.
	assertSameDeleteObjectsWorld(t, scalarRoot, batchRoot, scalarWalk, batchWalk)
	if !slices.Equal(batchWalk.objects, []string{"keep/x", "keep/y", "types/t/one", "types/t/two"}) {
		t.Fatalf("objects after delete = %v", batchWalk.objects)
	}
	for _, q := range batchWalk.quads {
		for _, key := range world.SortDeleteObjectKeys(keys) {
			if strings.Contains(q, "<"+key+">") {
				t.Fatalf("quad of deleted %s survived: %s", key, q)
			}
		}
	}
	if len(batchWalk.quads) != 2 {
		t.Fatalf("quads after delete = %v", batchWalk.quads)
	}
}

// TestDeleteObjectsMatchesScalarAtScale checks the same equality for a batch
// spanning many object-tree pages, including objects created and linked in
// the deleting transaction itself.
func TestDeleteObjectsMatchesScalarAtScale(t *testing.T) {
	// Open an empty writable World.
	ctx := t.Context()
	ws, ocs, cleanup := newTestWorld(t, ctx)
	defer cleanup()

	// Create many objects.
	rng := rand.New(rand.NewPCG(1, 2))
	const count = 1500
	objKey := func(i int) string { return fmt.Sprintf("obj/%05d", i) }
	for i := range count {
		createTestObject(t, ctx, ws, objKey(i))
	}

	// Type every third object and link each to three random objects.
	for i := range count {
		if i%3 == 0 {
			if err := world_types.SetObjectType(ctx, ws, objKey(i), fmt.Sprintf("t/%d", i%5)); err != nil {
				t.Fatal(err)
			}
		}
		for range 3 {
			q := world.NewGraphQuadWithKeys(objKey(i), "<link>", objKey(rng.IntN(count)), "")
			if err := ws.SetGraphQuad(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Commit the seed and keep its root as the shared base.
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	base := ws.GetRootRef().Clone()

	// Pick an unsorted batch with repeats, absent keys and the new objects.
	var keys []string
	for range count / 2 {
		keys = append(keys, objKey(rng.IntN(count)))
	}
	keys = append(keys, "new/0", "new/1", "absent/0", keys[0], keys[1])
	rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })

	// Create and link two objects in the deleting transaction itself.
	prep := func(ws *WorldState) {
		for i, key := range []string{"new/0", "new/1"} {
			createTestObject(t, ctx, ws, key)
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, "<link>", objKey(i), "")); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Delete the batch both ways from the same committed root.
	scalarRoot, scalarWalk := deleteObjectsBranch(t, ctx, ocs, base, prep, func(ws *WorldState) {
		for _, key := range world.SortDeleteObjectKeys(keys) {
			if _, err := ws.DeleteObject(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
	})
	var deleted []bool
	batchRoot, batchWalk := deleteObjectsBranch(t, ctx, ocs, base, prep, func(ws *WorldState) {
		var err error
		deleted, err = ws.DeleteObjects(ctx, keys)
		if err != nil {
			t.Fatal(err)
		}
	})

	// Require the same World and one removal per distinct present key.
	assertSameDeleteObjectsWorld(t, scalarRoot, batchRoot, scalarWalk, batchWalk)
	removed := len(world.DeletedObjectKeys(keys, deleted))
	if want := len(world.SortDeleteObjectKeys(keys)) - 1; removed != want {
		t.Fatalf("removed %d objects, want %d", removed, want)
	}
	if got := count + 2 + 5 - removed; len(batchWalk.objects) != got {
		t.Fatalf("objects after delete = %d, want %d", len(batchWalk.objects), got)
	}
}

// deleteObjectsBranch opens a writable World at base, runs prep and del on
// it, commits, and returns the committed root and its walk.
func deleteObjectsBranch(
	t *testing.T,
	ctx context.Context,
	ocs *bucket_lookup.Cursor,
	base *block.BlockRef,
	prep, del func(ws *WorldState),
) (*block.BlockRef, *deleteObjectsWalk) {
	// Open the World at the shared base root.
	t.Helper()
	ocs.SetRootRef(base.Clone())
	ws, err := BuildMockWorldState(ctx, logrus.NewEntry(logrus.New()), true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Discard()

	// Apply the branch's writes and commit them.
	if prep != nil {
		prep(ws)
	}
	del(ws)
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ws.GetRootRef().Clone(), walkDeleteObjectsWorld(t, ctx, ws)
}

// walkDeleteObjectsWorld lists every object, quad and type count of ws.
func walkDeleteObjectsWorld(t *testing.T, ctx context.Context, ws world.WorldState) *deleteObjectsWalk {
	// List the object keys in order.
	t.Helper()
	walk := &deleteObjectsWalk{}
	iter := ws.IterateObjects(ctx, "", false)
	for iter.Next() {
		walk.objects = append(walk.objects, iter.Key())
	}
	err := iter.Err()
	iter.Close()
	if err != nil {
		t.Fatal(err)
	}

	// List every quad in a stable order.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", "", ""), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range quads {
		s := q.GetSubject() + " " + q.GetPredicate() + " " + q.GetObj()
		if q.GetLabel() != "" {
			s += " " + q.GetLabel()
		}
		walk.quads = append(walk.quads, s)
	}
	slices.Sort(walk.quads)

	// Read the type counts and the sequence number.
	counts, err := ws.ListTypeCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range counts {
		walk.types = append(walk.types, fmt.Sprintf("%s=%d", c.GetTypeId(), c.GetCount()))
	}
	walk.seqno, err = ws.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return walk
}

// assertSameDeleteObjectsWorld requires equal roots and equal walks.
func assertSameDeleteObjectsWorld(t *testing.T, scalarRoot, batchRoot *block.BlockRef, scalarWalk, batchWalk *deleteObjectsWalk) {
	// Compare the walks first, which name what differs.
	t.Helper()
	if !slices.Equal(scalarWalk.objects, batchWalk.objects) {
		t.Fatalf("objects differ: scalar %d, batch %d", len(scalarWalk.objects), len(batchWalk.objects))
	}
	if !slices.Equal(scalarWalk.quads, batchWalk.quads) {
		t.Fatalf("quads differ: scalar %d, batch %d", len(scalarWalk.quads), len(batchWalk.quads))
	}
	if !slices.Equal(scalarWalk.types, batchWalk.types) {
		t.Fatalf("type counts differ: scalar %v, batch %v", scalarWalk.types, batchWalk.types)
	}
	if scalarWalk.seqno != batchWalk.seqno {
		t.Fatalf("seqno differs: scalar %d, batch %d", scalarWalk.seqno, batchWalk.seqno)
	}

	// Require the byte-identical committed World root.
	if !scalarRoot.EqualVT(batchRoot) {
		t.Fatalf("root differs: scalar %s, batch %s", scalarRoot.MarshalString(), batchRoot.MarshalString())
	}
}
