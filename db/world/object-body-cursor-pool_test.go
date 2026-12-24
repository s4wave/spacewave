package world_test

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestObjectBodyCursorPoolAggregateBudgetAndConcurrency verifies that an
// ObjectBodyCursorPool bounds aggregate retained bytes across multiple
// concurrent subscriber cursors, evicts cleanly without deadlock under -race,
// and releases all bytes when cursors close.
func TestObjectBodyCursorPoolAggregateBudgetAndConcurrency(t *testing.T) {
	// Seed 32 objects of 1 KiB each in an in-memory World engine.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const objCount = 32
	keys := make([]string, objCount)
	err = world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		stage, err := ws.StageWorldState(ctx)
		if err != nil {
			return err
		}
		defer stage.Release()
		sc, err := stage.BuildStorageCursor(ctx)
		if err != nil {
			return err
		}
		defer sc.Release()
		for i := range objCount {
			keys[i] = fmt.Sprintf("pool/obj-%02d", i)
			ref, _, err := sc.PutBlock(ctx, bytes.Repeat([]byte{byte('a' + i%26)}, 1024), nil)
			if err != nil {
				return err
			}
			obj, err := ws.CreateObject(ctx, keys[i], &bucket.ObjectRef{RootRef: ref})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create 4 independent cursors sharing an 8 KiB aggregate pool budget.
	const poolCap int64 = 8 << 10
	pool := world.NewObjectBodyCursorPool(poolCap)
	cursors := make([]*world.ObjectBodyCursor, 4)
	for i := range cursors {
		cursors[i] = world.NewObjectBodyCursorWithPool(tb.Engine, 4<<10, pool)
	}

	// Run concurrent ReadStatePage, InvalidateKeys, and Reset across all 4 cursors.
	var wg sync.WaitGroup
	for id, cur := range cursors {
		wg.Add(1)
		go func(id int, cur *world.ObjectBodyCursor) {
			defer wg.Done()
			for round := range 8 {
				tx, err := tb.Engine.NewTransaction(ctx, false)
				if err != nil {
					t.Errorf("cursor %d round %d NewTransaction: %v", id, round, err)
					return
				}
				lo := (id*8 + round) % objCount
				slice := make([]string, 8)
				for j := range 8 {
					slice[j] = keys[(lo+j)%objCount]
				}
				bodies, _, _, err := cur.ReadStatePage(ctx, tx, slice, world.ObjectBodiesBatchByteBudget)
				tx.Discard()
				if err != nil {
					t.Errorf("cursor %d round %d ReadStatePage: %v", id, round, err)
					return
				}
				if len(bodies) != len(slice) {
					t.Errorf("cursor %d round %d bodies=%d, want %d", id, round, len(bodies), len(slice))
					return
				}
				if round%3 == 0 {
					cur.InvalidateKeys(slice[:2])
				}
				if round == 5 && id == 0 {
					cur.Reset()
				}
			}
		}(id, cur)
	}
	wg.Wait()

	// Check pool invariants: aggregate bytes stayed bounded and evictions ran.
	stats := pool.Stats()
	if stats.ActiveCursors != 4 {
		t.Fatalf("active cursors = %d, want 4", stats.ActiveCursors)
	}
	if stats.RetainedBytes > poolCap {
		t.Fatalf("aggregate retained bytes = %d, exceeds pool cap %d", stats.RetainedBytes, poolCap)
	}
	if stats.Evictions == 0 {
		t.Fatal("expected pool evictions under 8 KiB aggregate cap")
	}

	// Lowering the ceiling trims the cursors to it, and a body over it is refused.
	pool.SetMaxBytes(2 << 10)
	if st := pool.Stats(); st.MaxAggregateBytes != 2<<10 || st.RetainedBytes > 2<<10 {
		t.Fatalf("after lowering: retained=%d of %d", st.RetainedBytes, st.MaxAggregateBytes)
	}
	pool.SetMaxBytes(512)
	tx, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, _, _, err := cursors[0].ReadStatePage(ctx, tx, keys[:4], world.ObjectBodiesBatchByteBudget); err != nil {
		t.Fatal(err)
	}
	if st := pool.Stats(); st.RetainedBytes != 0 {
		t.Fatalf("a 512 byte pool retained %d bytes of 1 KiB bodies", st.RetainedBytes)
	}

	// Raising the ceiling lets the cursors retain past the old one.
	pool.SetMaxBytes(64 << 10)
	for i, cur := range cursors {
		if _, _, _, err := cur.ReadStatePage(ctx, tx, keys[i*4:i*4+4], world.ObjectBodiesBatchByteBudget); err != nil {
			t.Fatal(err)
		}
	}
	if st := pool.Stats(); st.RetainedBytes <= poolCap {
		t.Fatalf("raised pool retains %d bytes, want over %d", st.RetainedBytes, poolCap)
	}

	// Closing every cursor must release all retained bytes and decrement active count.
	for _, cur := range cursors {
		cur.Close()
		cur.Close()
	}
	after := pool.Stats()
	if after.ActiveCursors != 0 || after.RetainedBytes != 0 {
		t.Fatalf("after Close: active=%d retained=%d, want 0/0", after.ActiveCursors, after.RetainedBytes)
	}
}
