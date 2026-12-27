package world_block

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"

	cayley_proto "github.com/aperturerobotics/cayley/graph/proto"
	"github.com/aperturerobotics/cayley/quad"
	"github.com/aperturerobotics/cayley/quad/pquads"
	"github.com/s4wave/spacewave/db/block"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	kvtx_block_okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestAuditGraphLogFindsLostRecords drops the log records of one quad and the
// node only that quad references, and checks the audit finds both: the quad
// whole from its postings, the node's value from the object keys.
func TestAuditGraphLogFindsLostRecords(t *testing.T) {
	// Open a World with three objects and two edges.
	ctx := t.Context()
	store := block_store_kvtx.NewKVTxBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
	btx, bcs := block.NewTransaction(store, nil, nil, nil)
	ws, err := NewWorldState(ctx, logrus.NewEntry(logrus.New()), true, btx, bcs, store, nil, world_mock.LookupMockOp, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "lost"} {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []world.GraphQuad{
		world.NewGraphQuadWithKeys("a", "<next>", "b", ""),
		world.NewGraphQuadWithKeys("b", "<next>", "lost", ""),
	} {
		if err := ws.SetGraphQuad(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.flushGraphWrites(ctx); err != nil {
		t.Fatal(err)
	}

	// Find the node "lost" and the quad referencing it in the log.
	tree := ws.graphTree.(*kvtx_block_okra.Tx)
	var records []cayley_proto.Primitive
	err = tree.Salvage(ctx, []byte("l/"), []byte("l0"), func(entry kvtx_block_okra.BuildEntry) bool {
		data, _, err := tree.Get(ctx, entry.Key)
		if err != nil {
			t.Fatal(err)
		}
		var p cayley_proto.Primitive
		if err := p.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		records = append(records, p)
		return true
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var lostNode, lostQuad, next uint64
	for _, p := range records {
		if !p.IsNode() {
			continue
		}
		v, err := pquads.UnmarshalValue(ctx, p.Value)
		if err != nil {
			t.Fatal(err)
		}
		switch v {
		case quad.IRI("lost"):
			lostNode = p.ID
		case quad.IRI("next"):
			next = p.ID
		}
	}
	for _, p := range records {
		if !p.IsNode() && p.Object == lostNode {
			lostQuad = p.ID
		}
	}
	if lostNode == 0 || lostQuad == 0 || next == 0 {
		t.Fatalf("log records not found: node=%d quad=%d next=%d", lostNode, lostQuad, next)
	}

	// Drop both log records, as a missing page would.
	for _, id := range []uint64{lostNode, lostQuad} {
		if err := tree.Delete(ctx, graphLogKey(id)); err != nil {
			t.Fatal(err)
		}
	}

	// Audit the log.
	audit, err := ws.AuditGraphLog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.MissingQuads) != 1 || len(audit.MissingNodes) != 1 {
		t.Fatalf("missing quads=%d nodes=%d, want 1 and 1", len(audit.MissingQuads), len(audit.MissingNodes))
	}
	mq := audit.MissingQuads[0]
	if mq.ID != lostQuad || !mq.Complete() || mq.Dirs[1] != next || mq.Dirs[2] != lostNode {
		t.Errorf("missing quad = %+v, want ID %d predicate %d object %d", mq, lostQuad, next, lostNode)
	}
	mn := audit.MissingNodes[0]
	if mn.ID != lostNode || mn.Value != quad.IRI("lost") || mn.Refs != 1 || mn.KnownRefs != 1 {
		t.Errorf("missing node = %+v, want ID %d value <lost> refs 1", mn, lostNode)
	}
	if audit.NodeValues[next] != quad.IRI("next") {
		t.Errorf("predicate value = %v, want <next>", audit.NodeValues[next])
	}
	if audit.Size != 2 || audit.Quads != 1 {
		t.Errorf("size=%d readable quads=%d, want 2 and 1", audit.Size, audit.Quads)
	}
}

// TestInSortedHolesMatchesScan compares the search for the missing page that
// holds a key with a scan of every page, on random key ranges.
func TestInSortedHolesMatchesScan(t *testing.T) {
	// scan is the plain definition: some range holds the key.
	scan := func(holes []kvtx_block_okra.SalvageHole, key []byte) bool {
		return slices.ContainsFunc(holes, func(h kvtx_block_okra.SalvageHole) bool {
			return (len(h.Low) == 0 || bytes.Compare(key, h.Low) >= 0) && (len(h.High) == 0 || bytes.Compare(key, h.High) < 0)
		})
	}

	// Count the shapes the rounds cover, so the test cannot miss one.
	var none, openLow, openHigh, adjacent, all, in, out int
	rng := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		// Cut the log's keys at random IDs, in key order.
		cuts := make([][]byte, rng.IntN(12))
		for i := range cuts {
			cuts[i] = graphLogKey(rng.Uint64N(400))
		}
		slices.SortFunc(cuts, bytes.Compare)
		cuts = slices.CompactFunc(cuts, bytes.Equal)

		// Lose some of the pages between the cuts. The first and the last page
		// are open on one side, and a single page on both.
		var holes []kvtx_block_okra.SalvageHole
		lost := -2
		for i := 0; i <= len(cuts); i++ {
			if rng.IntN(2) == 0 {
				continue
			}
			var hole kvtx_block_okra.SalvageHole
			if i > 0 {
				hole.Low = cuts[i-1]
			} else {
				openLow++
			}
			if i < len(cuts) {
				hole.High = cuts[i]
			} else {
				openHigh++
			}
			if len(cuts) == 0 {
				all++
			}
			if lost == i-1 {
				adjacent++
			}
			lost = i
			holes = append(holes, hole)
		}
		if len(holes) == 0 {
			none++
		}

		// Try every ID, the bounds of each page included.
		for id := range uint64(401) {
			key := graphLogKey(id)
			want := scan(holes, key)
			if got := inSortedHoles(holes, key); got != want {
				t.Fatalf("key %q in %d holes = %v, want %v", key, len(holes), got, want)
			}
			if want {
				in++
			} else {
				out++
			}
		}
	}
	if none == 0 || openLow == 0 || openHigh == 0 || adjacent == 0 || all == 0 || in == 0 || out == 0 {
		t.Fatalf("rounds missed a shape: none=%d open low=%d open high=%d adjacent=%d all=%d in=%d out=%d", none, openLow, openHigh, adjacent, all, in, out)
	}
}

// TestGraphAuditStopsWhenCanceled ends the context of each step that loops over
// the lost records. The step must return the context's error and leave no part
// of its result in the report.
func TestGraphAuditStopsWhenCanceled(t *testing.T) {
	// Lose a few quads and nodes, none with a hash that needs the tree.
	a := &graphAudit{
		report:   &GraphLogAudit{},
		missingQ: make(map[uint64]*GraphMissingQuad),
		missingN: make(map[uint64]*GraphMissingNode),
	}
	for id := range uint64(8) {
		a.missingQ[id] = &GraphMissingQuad{ID: id}
		a.missingN[id+8] = &GraphMissingNode{ID: id + 8, Refs: -1}
	}

	// Run each step under an ended context.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, step := range map[string]func(context.Context) error{
		"resolveNodes": a.resolveNodes,
		"finish":       a.finish,
	} {
		if err := step(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("%s returned %v, want the context's error", name, err)
		}
	}
	if len(a.report.MissingQuads) != 0 || len(a.report.MissingNodes) != 0 {
		t.Errorf("a canceled audit reported %d quads and %d nodes", len(a.report.MissingQuads), len(a.report.MissingNodes))
	}

	// Under a live context the same records are reported in ID order.
	if err := a.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(a.report.MissingQuads) != 8 || len(a.report.MissingNodes) != 8 || a.report.MissingQuads[7].ID != 7 || a.report.MissingNodes[0].ID != 8 {
		t.Errorf("a whole audit reported %d quads and %d nodes", len(a.report.MissingQuads), len(a.report.MissingNodes))
	}
}
