//go:build !js

package resource_world_test

import (
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// TestWorldStateDeleteObjectsBatch verifies that a remote client deletes a
// batch of objects and their quads through the DeleteObjectsBatch RPC.
func TestWorldStateDeleteObjectsBatch(t *testing.T) {
	// Start a World testbed served through a resource client.
	ctx := context.Background()
	tb, tbCleanup := setupWorldTestbed(ctx, t)
	defer tbCleanup()
	resClient, engine, cleanup := setupWorldResourceClient(ctx, t, tb)
	defer cleanup()

	// Wrap the remote engine as a world.Engine.
	engineRef := resClient.CreateResourceReference(engine.GetResourceRef().GetResourceID())
	worldEngine, err := sdk_world_engine.NewSDKEngine(resClient, engineRef)
	if err != nil {
		engineRef.Release()
		t.Fatal(err)
	}
	defer worldEngine.Release()

	// Seed linked objects through the remote engine.
	err = world.ExecTransaction(ctx, worldEngine, true, func(ctx context.Context, ws world.WorldState) error {
		for _, key := range []string{"obj/a", "obj/b", "obj/c", "keep/x"} {
			obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		for _, q := range [][2]string{{"obj/a", "obj/b"}, {"obj/c", "obj/c"}, {"keep/x", "obj/a"}, {"keep/x", "keep/x"}} {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(q[0], "<ref>", q[1], "")); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Refuse a batch delete in a read transaction.
	readTx, err := worldEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = readTx.DeleteObjects(ctx, []string{"obj/a"})
	readTx.Discard()
	if err == nil {
		t.Fatal("read transaction deleted objects")
	}

	// Delete missing, duplicate and unsorted keys in one remote call.
	keys := []string{"obj/c", "missing/1", "obj/a", "obj/c", "obj/b"}
	var deleted []bool
	err = world.ExecTransaction(ctx, worldEngine, true, func(ctx context.Context, ws world.WorldState) error {
		var err error
		deleted, err = ws.DeleteObjects(ctx, keys)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{true, false, true, false, true}; !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %v, want %v", deleted, want)
	}

	// Read back the surviving objects and quads.
	var objects, quads []string
	err = world.ExecTransaction(ctx, worldEngine, false, func(ctx context.Context, ws world.WorldState) error {
		// Collect the seeded keys that still exist.
		objects, quads = nil, nil
		for _, key := range []string{"obj/a", "obj/b", "obj/c", "keep/x"} {
			found, err := ws.HasObject(ctx, key)
			if err != nil {
				return err
			}
			if found {
				objects = append(objects, key)
			}
		}

		// Collect every remaining quad.
		qs, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", "", ""), 0)
		if err != nil {
			return err
		}
		for _, q := range qs {
			quads = append(quads, q.GetSubject()+" "+q.GetObj())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Require only keep/x and its self link to remain.
	if !slices.Equal(objects, []string{"keep/x"}) {
		t.Fatalf("objects after delete = %v", objects)
	}
	if !slices.Equal(quads, []string{"<keep/x> <keep/x>"}) {
		t.Fatalf("quads after delete = %v", quads)
	}
}
