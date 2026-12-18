package refwalk

import (
	"context"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/bucket"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

// TestWalkPageTreeWorld walks a World of the page tree format written by a
// real Engine, whose object tree and graph tree are both page trees, and
// checks that the walk reads every block the store records under the head,
// each under its type: the pages of both trees, and every Object below a
// leaf of the object tree. A walk that did not pass the Object type through
// a page tree read the object records as untyped bytes and never reached an
// object's root.
func TestWalkPageTreeWorld(t *testing.T) {
	// Log only warnings, so the run shows what the walk could not read.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)

	// Open an empty cursor on a new block storage testbed.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	cursor, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()

	// Start a page tree World there and open an Engine on it.
	btx, bcs := cursor.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(world_block.WorldFormat_WORLD_FORMAT_PAGE_TREE, false), true)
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

	// Write objects with blob roots and link each to the next, enough that
	// both trees have an internal page over their leaves.
	const objects = 400
	ws := world.NewEngineWorldState(engine, true)
	for i := range objects {
		obj, _, err := world.CreateWorldObject(ctx, ws, "obj/"+strconv.Itoa(i), func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, []byte("body "+strconv.Itoa(i)), bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range objects * 3 {
		q := world.NewGraphQuadWithKeys("obj/"+strconv.Itoa(i%objects), "<link-"+strconv.Itoa(i)+">", "obj/"+strconv.Itoa((i+1)%objects), "")
		if err := ws.SetGraphQuad(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	head := engine.GetRootRef()

	// Walk the head, reading by its bytes whatever the walk cannot type and
	// comparing a scan of each typed block's bytes with its typed refs.
	w := NewWalker(le, tb.Volume, nil)
	defer w.Close()
	w.ScanUntyped()
	node, err := w.WorldNode(head, head.GetRootRef())
	if err != nil {
		t.Fatal(err)
	}

	// Count the typed blocks and check each block read.
	types := make(map[string]int)
	visited := make(map[string]bool)
	err = w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
		for _, rd := range batch {
			if !rd.Found || rd.DecodeErr != nil {
				t.Errorf("block %s: found %v, decode %v", rd.Node.Ref.MarshalString(), rd.Found, rd.DecodeErr)
			}
			if len(rd.ScanMissed) != 0 || len(rd.ScanExtra) != 0 {
				t.Errorf("block %s: a scan of its bytes missed %d typed refs and found %d others", rd.Node.Ref.MarshalString(), len(rd.ScanMissed), len(rd.ScanExtra))
			}
			visited[rd.Node.Ref.MarshalString()] = true
			if rd.Node.Ctor != nil {
				types[w.typeName(rd.Node.Ctor)]++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The walk typed every ref a page holds: the one kind of ref it could
	// not type is the root of an object, which these objects give no type.
	untyped := w.Untyped()
	if _, ok := untyped["object without a type"]; !ok || len(untyped) != 1 {
		t.Fatalf("untyped refs: %v", untyped)
	}

	// The walk typed the World, the pages of both trees and every Object.
	pages := types[w.typeName(kvtx_block_pagetree.NewPageBlock)]
	if types[w.typeName(world_block.NewWorldBlock)] != 1 || types[w.typeName(world_block.NewObjectBlock)] != objects || pages < 6 {
		t.Fatalf("typed blocks: %v", types)
	}

	// Every block the store records under the head was read.
	reachable := recordedRefs(t, tb.Volume, head)
	for ref := range reachable {
		if !visited[ref] {
			t.Fatalf("block %s under the head was not read", ref)
		}
	}
	if len(visited) != len(reachable) {
		t.Fatalf("walk read %d blocks, the store records %d under the head", len(visited), len(reachable))
	}
}

// recordedRefs returns the blocks under head by the refs store recorded as
// each was written.
func recordedRefs(t *testing.T, store block.StoreOps, head *bucket.ObjectRef) map[string]bool {
	// Start at the head's root block.
	t.Helper()
	ctx := t.Context()
	seen := make(map[string]bool)
	pending := []*block.BlockRef{head.GetRootRef()}

	// Follow the recorded refs until no block is left.
	for len(pending) != 0 {
		// Take the next block not yet read.
		ref := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if ref.GetEmpty() || seen[ref.MarshalString()] {
			continue
		}

		// Follow the refs the store recorded for it.
		stored, err := store.GetStoredBlock(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if stored == nil || !stored.GetRefsSource().Recorded() {
			t.Fatalf("block %s has no recorded refs", ref.MarshalString())
		}
		seen[ref.MarshalString()] = true
		pending = append(pending, stored.GetRefs()...)
	}
	return seen
}
