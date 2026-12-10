package world_block_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	"github.com/s4wave/spacewave/db/world/viewstream"
	world_vlogger "github.com/s4wave/spacewave/db/world/vlogger"
	"github.com/sirupsen/logrus"
)

// TestWaitObjectChange checks that WaitObjectChange ends when a seen object is
// created, deleted, or given a different root at the same revision, including
// through wrapped engines and transactions.
func TestWaitObjectChange(t *testing.T) {
	// Create one of two objects on a World Engine.
	ctx := t.Context()
	eng, cleanup := setupWorldWriteBench(ctx, t)
	defer cleanup()
	ws := world.NewEngineWorldState(eng, true)
	obj, err := ws.CreateObject(ctx, "wait/present", nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	world.ReleaseObjectState(obj)

	// Creating the missing object ends a wait on both.
	seen, err := world.GetObjectRootRefsBatch(ctx, ws, []string{"wait/present", "wait/missing"})
	if err != nil {
		t.Fatal(err.Error())
	}
	waitObjectChangeAfter(ctx, t, ws, seen, func() error {
		obj, err := ws.CreateObject(ctx, "wait/missing", nil)
		world.ReleaseObjectState(obj)
		return err
	})

	// A seen read with GetObjectRoot holds until the object changes.
	seenRoot, err := world.GetObjectRoot(ctx, ws, "wait/present")
	if err != nil {
		t.Fatal(err.Error())
	}
	waitObjectChangeAfter(ctx, t, ws, []*world.ObjectRootRef{seenRoot}, func() error {
		obj, err := world.MustGetObject(ctx, ws, "wait/present")
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		_, err = obj.IncrementRev(ctx)
		return err
	})

	// Deleting the present object ends a wait on it alone.
	seen, err = world.GetObjectRootRefsBatch(ctx, ws, []string{"wait/present"})
	if err != nil {
		t.Fatal(err.Error())
	}
	waitObjectChangeAfter(ctx, t, ws, seen, func() error {
		_, err := ws.DeleteObject(ctx, "wait/present")
		return err
	})

	// Wrapped engines must wake on a same-revision root change.
	t.Run("same-revision-wrapped", func(t *testing.T) {
		testWaitObjectChangeSameRevWrapped(t)
	})

	// NestedEngine must wake on a same-revision root change of the outer and
	// nested objects.
	t.Run("same-revision-nested", func(t *testing.T) {
		testWaitObjectChangeSameRevNested(t)
	})

	// Transaction wrappers must implement ObjectRootWaiter and wake on a
	// pending write in the same transaction.
	t.Run("tx-wrappers", func(t *testing.T) {
		testWaitObjectChangeTxWrappers(t)
	})
}

// testWaitObjectChangeSameRevWrapped checks that wrapped engines (vlogger and
// Pacer) wake WaitObjectChange when SetRootRef installs a different root for an
// object at the same revision.
func testWaitObjectChangeSameRevWrapped(t *testing.T) {
	// Open a block Engine and build two heads with the same object revision
	// and different roots.
	ctx := t.Context()
	eng := newWaitRevEngine(t)
	le := logrus.NewEntry(logrus.New())
	const key = "wait/same-rev"
	baseRef := eng.GetRootRef().Clone()
	headA := writeExampleObjectHead(t, ctx, eng, key, "first")
	if err := eng.SetRootRef(ctx, baseRef); err != nil {
		t.Fatal(err)
	}
	headB := writeExampleObjectHead(t, ctx, eng, key, "second")

	// Check each wrapped engine against the same-revision root swap.
	cases := []struct {
		name string
		eng  world.Engine
	}{
		{name: "vlogger", eng: world_vlogger.NewEngine(le, eng)},
		{name: "pacer", eng: viewstream.NewPacer(eng, nil, 0, nil, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Reset to headA and read the seen root through the wrapper.
			if err := eng.SetRootRef(ctx, headA); err != nil {
				t.Fatal(err)
			}
			ws := world.NewEngineWorldState(tc.eng, false)
			seen, err := world.GetObjectRoot(ctx, ws, key)
			if err != nil {
				t.Fatal(err)
			}

			// Swap to headB (same revision, different root) and require the wait
			// to wake.
			waitObjectChangeAfter(ctx, t, ws, []*world.ObjectRootRef{seen}, func() error {
				return eng.SetRootRef(ctx, headB)
			})
		})
	}
}

// testWaitObjectChangeSameRevNested checks that NestedEngine wakes
// WaitObjectChange when the outer NestedWorld object changes root at the same
// revision and gives the nested object a different root at the same revision.
func testWaitObjectChangeSameRevNested(t *testing.T) {
	// Build two outer heads that each publish a NestedWorld at the same outer
	// revision, with the nested object at the same revision and different roots.
	ctx := t.Context()
	eng := newWaitRevEngine(t)
	le := logrus.NewEntry(logrus.New())
	const outerKey = "projection/wait-same-rev"
	const innerKey = "inner"
	baseRef := eng.GetRootRef().Clone()
	headA := publishNestedExampleHead(t, ctx, eng, outerKey, innerKey, "nested-first")
	if err := eng.SetRootRef(ctx, baseRef); err != nil {
		t.Fatal(err)
	}
	headB := publishNestedExampleHead(t, ctx, eng, outerKey, innerKey, "nested-second")

	// Reset to headA and read the nested object's root through NestedEngine.
	if err := eng.SetRootRef(ctx, headA); err != nil {
		t.Fatal(err)
	}
	nestedEng := world_block.NewNestedEngine(le, eng, eng, nil, outerKey)
	ws := world.NewEngineWorldState(nestedEng, false)
	seen, err := world.GetObjectRoot(ctx, ws, innerKey)
	if err != nil {
		t.Fatal(err)
	}

	// Swap to headB and require the nested wait to wake.
	waitObjectChangeAfter(ctx, t, ws, []*world.ObjectRootRef{seen}, func() error {
		return eng.SetRootRef(ctx, headB)
	})
}

// testWaitObjectChangeTxWrappers checks that block transaction states and their
// wrappers (EngineTx, recorded WorldState, BudgetWorldState, vlogger WorldState)
// implement ObjectRootWaiter and wake on a pending object change.
func testWaitObjectChangeTxWrappers(t *testing.T) {
	// Open a write EngineTx and wrap it through the recorder, budget and
	// vlogger states.
	ctx := t.Context()
	eng := newWaitRevEngine(t)
	le := logrus.NewEntry(logrus.New())
	etx, err := eng.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer etx.Discard()
	rec, err := world_block_tx.NewWorldState(ctx, etx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Discard()
	budget := world_block_tx.NewBudgetWorldState(rec, 1<<20)
	logged := world_vlogger.NewWorldState(le, budget)

	// Verify each wrapper satisfies ObjectRootWaiter and wakes on a pending
	// object creation.
	for _, ws := range []world.WorldState{etx, rec, budget, logged} {
		if _, ok := ws.(world.ObjectRootWaiter); !ok {
			t.Fatalf("%T does not implement world.ObjectRootWaiter", ws)
		}
	}
	seen, err := world.GetObjectRoot(ctx, logged, "wait/tx-created")
	if err != nil {
		t.Fatal(err)
	}
	waitObjectChangeAfter(ctx, t, logged, []*world.ObjectRootRef{seen}, func() error {
		obj, err := logged.CreateObject(ctx, "wait/tx-created", nil)
		world.ReleaseObjectState(obj)
		return err
	})
}

// writeExampleObjectHead writes an Example block to key on eng and returns the
// resulting World root ref.
func writeExampleObjectHead(t *testing.T, ctx context.Context, eng *world_block.Engine, key, msg string) *bucket.ObjectRef {
	// Write the object body in one write transaction.
	t.Helper()
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(block_mock.NewExample(msg), true)
			return nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng.GetRootRef().Clone()
}

// publishNestedExampleHead imports a nested World with one object and publishes
// it at outerKey, returning the resulting outer World root ref.
func publishNestedExampleHead(
	t *testing.T,
	ctx context.Context,
	eng *world_block.Engine,
	outerKey, innerKey, msg string,
) *bucket.ObjectRef {
	// Import the nested snapshot into the outer bucket.
	t.Helper()
	nestedRef, err := world_block.ImportSnapshot(ctx, engineStage(t, eng), maps.All(map[string]block.Block{
		innerKey: block_mock.NewExample(msg),
	}), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Publish the nested World under outerKey.
	bucketID := eng.GetRootRef().GetBucketId()
	err = world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, outerKey, true, func(cursor *block.Cursor) error {
			nested, err := world_block.NewNestedWorld(bucketID, nestedRef, nil)
			if err != nil {
				return err
			}
			cursor.SetBlock(nested, true)
			return nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng.GetRootRef().Clone()
}

// holdWait is how long a wait must hold before the test makes its change.
const holdWait = 50 * time.Millisecond

// waitChangeTimeout bounds how long waitObjectChangeAfter waits for a change
// to wake the waiter.
const waitChangeTimeout = 1 * time.Second

// waitObjectChangeAfter waits for a change to seen and checks that the wait
// ends only after change runs. The wait must hold for holdWait first, so a
// seen ref that never matches the engine's reread fails here.
func waitObjectChangeAfter(ctx context.Context, t *testing.T, ws world.WorldState, seen []*world.ObjectRootRef, change func() error) {
	// Start the wait with a bounded context and check that it holds.
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, waitChangeTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- world.WaitObjectChange(waitCtx, ws, seen...)
	}()
	select {
	case err := <-done:
		t.Fatalf("wait ended before the change: %v", err)
	case <-time.After(holdWait):
	}

	// Make the change and expect the wait to end before waitChangeTimeout.
	if err := change(); err != nil {
		t.Fatal(err.Error())
	}
	if err := <-done; err != nil {
		t.Fatal(err.Error())
	}
}
