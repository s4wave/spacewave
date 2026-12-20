package world_block

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// newIterateTestWorld builds a writable World of format holding a chain of
// objects, each linked to the next by "next" and to the hub by "hub".
func newIterateTestWorld(t *testing.T, ctx context.Context, format WorldFormat, objects int) *WorldState {
	// Build the testbed and its empty cursor.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ocs.Release)

	// Write the initial World root in the requested format and open it.
	btx, bcs := ocs.BuildTransaction(nil)
	bcs.SetBlock(NewWorld(format, false), true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	ocs.SetRootRef(rootRef)
	ws, err := BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ws.Discard)

	// Create the objects and link them to the hub and to their successor.
	createTestObject(t, ctx, ws, "hub")
	for i := range objects {
		createTestObject(t, ctx, ws, fmt.Sprintf("obj-%d", i))
	}
	for i := range objects {
		key := fmt.Sprintf("obj-%d", i)
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, "hub", "hub", "")); err != nil {
			t.Fatal(err)
		}
		if i+1 < objects {
			next := fmt.Sprintf("obj-%d", i+1)
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, "next", next, "")); err != nil {
				t.Fatal(err)
			}
		}
	}
	return ws
}

// TestIterateGraphQuads checks, for each World format, that IterateGraphQuads
// yields the quads LookupGraphQuads returns, that the callback's error stops
// it and returns unchanged, that a canceled context ends it, and that
// LookupGraphQuads honors its limit through the iteration.
func TestIterateGraphQuads(t *testing.T) {
	formats := map[string]WorldFormat{
		"kv":        WorldFormat_WORLD_FORMAT_CAYLEY_KV,
		"nodegraph": WorldFormat_WORLD_FORMAT_NODE_GRAPH,
	}
	for name, format := range formats {
		t.Run(name, func(t *testing.T) {
			// Build a World and the filters of each shape.
			ctx := t.Context()
			ws := newIterateTestWorld(t, ctx, format, 12)
			filters := []world.GraphQuad{
				world.NewGraphQuadWithKeys("", "hub", "", ""),
				world.NewGraphQuadWithKeys("obj-3", "", "", ""),
				world.NewGraphQuadWithKeys("", "", "hub", ""),
				world.NewGraphQuadWithKeys("obj-3", "next", "", ""),
				world.NewGraphQuadWithKeys("missing", "next", "", ""),
				world.NewGraphQuad("", "", "", ""),
				nil,
			}

			// Each iteration yields the lookup's quads in its order.
			for _, filter := range filters {
				want, err := ws.LookupGraphQuads(ctx, filter, 0)
				if err != nil {
					t.Fatal(err)
				}
				var got []world.GraphQuad
				err = ws.IterateGraphQuads(ctx, filter, func(q world.GraphQuad) error {
					got = append(got, q)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if !slices.EqualFunc(got, want, func(a, b world.GraphQuad) bool {
					return a.GetSubject() == b.GetSubject() && a.GetPredicate() == b.GetPredicate() &&
						a.GetObj() == b.GetObj() && a.GetLabel() == b.GetLabel()
				}) {
					t.Fatalf("filter %v: iterated %d quads, lookup %d", filter, len(got), len(want))
				}
			}

			// A callback error stops the iteration at once and is returned as is.
			stop := errors.New("stop")
			var calls int
			err := ws.IterateGraphQuads(ctx, world.NewGraphQuadWithKeys("", "hub", "", ""), func(world.GraphQuad) error {
				calls++
				if calls == 3 {
					return stop
				}
				return nil
			})
			if err != stop || calls != 3 {
				t.Fatalf("stop: err=%v calls=%d, want the callback error after 3", err, calls)
			}

			// A canceled context ends the iteration with its error.
			cctx, cancel := context.WithCancel(ctx)
			calls = 0
			err = ws.IterateGraphQuads(cctx, world.NewGraphQuadWithKeys("", "hub", "", ""), func(world.GraphQuad) error {
				calls++
				cancel()
				return nil
			})
			if !errors.Is(err, context.Canceled) || calls != 1 {
				t.Fatalf("cancel: err=%v calls=%d, want context.Canceled after 1", err, calls)
			}

			// The lookup limit stops the iteration without leaking its sentinel.
			found, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", "hub", "", ""), 4)
			if err != nil || len(found) != 4 {
				t.Fatalf("limit: found %d quads, err %v, want 4 and no error", len(found), err)
			}
		})
	}
}

// TestGraphQuadsKVUseBatchedReads checks that a Cayley KV World reaches its
// store's batched reads for one-filter lookups and iterations: lookups
// through the batch collector, and iterations through the store's streamer,
// which reads in the collector's batches and holds one batch of quads. The
// plain handle iterator reads each quad's primitives one at a time, which
// made production cold starts read the graph roughly a hundred times more
// slowly, and collecting a whole filter held every edge during KeyIndex
// builds.
func TestGraphQuadsKVUseBatchedReads(t *testing.T) {
	// Open a Cayley KV World and its graph store.
	ctx := t.Context()
	ws := newIterateTestWorld(t, ctx, WorldFormat_WORLD_FORMAT_CAYLEY_KV, 4)
	graphHd, err := ws.graph(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Iterations stream, and lookups collect in batches.
	if _, ok := graphHd.QuadStore.(graphQuadStreamer); !ok {
		t.Fatal("KV World has no streamer; iterations would collect every quad of the filter before the callback runs")
	}
	if ws.format.batchCollector(graphHd.QuadStore, 1) == nil {
		t.Fatal("KV World has no one-filter batch collector; lookups would read each quad's primitives one at a time")
	}
}
