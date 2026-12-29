//go:build !js

package s4wave_flowgraph_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestReadFlowgraphChanges checks that each authored edit reads back from the
// World changelog as one revision, in order.
func TestReadFlowgraphChanges(t *testing.T) {
	// Start a World that keeps its changelog.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
	engine := tb.Engine

	// commit applies fn in one committed write transaction.
	commit := func(fn func(tx world.Tx) error) {
		t.Helper()
		tx, err := engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := fn(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	update := func(key string, request *flowgraph.UpdateFlowgraphRequest) {
		t.Helper()
		commit(func(tx world.Tx) error {
			_, err := flowgraph.UpdateFlowgraph(ctx, tx, key, request)
			return err
		})
	}

	// Seed the placement destinations and two graphs.
	commit(func(tx world.Tx) error {
		for _, key := range []string{"device/thumper", "device/laptop", "actor/first", "actor/second"} {
			obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
				cursor.SetBlock(&s4wave_device.Device{PeerId: key, Label: key}, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if key == "device/thumper" || key == "device/laptop" {
				if err := world_types.SetObjectType(ctx, tx, key, s4wave_device.DeviceTypeID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	for _, key := range []string{"flowgraph/first", "flowgraph/second"} {
		commit(func(tx world.Tx) error {
			_, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: key, Name: key}, "")
			return err
		})
	}

	// Edit nodes, a connection, a placement alone, and a node removal,
	// with an edit to the other graph in between.
	nodes := graphNodes()
	connections := map[string]*flowgraph.FlowgraphConnection{
		"forward": {OutputNode: "tcp", OutputPort: "stream", InputNode: "local", InputPort: "stream"},
	}
	moved := map[string]*flowgraph.FlowgraphPlacements{
		"step": {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR, ObjectKey: "actor/second"}}},
	}
	update("flowgraph/first", nodes)
	update("flowgraph/second", graphNodes())
	update("flowgraph/first", &flowgraph.UpdateFlowgraphRequest{SetConnections: connections})
	update("flowgraph/first", &flowgraph.UpdateFlowgraphRequest{SetPlacements: moved})
	update("flowgraph/first", &flowgraph.UpdateFlowgraphRequest{RemoveNodeIds: []string{"tcp"}})

	// Read the history newest first.
	read, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Discard()
	history, err := flowgraph.ReadFlowgraphChanges(ctx, read, "flowgraph/first", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Require each edit as one revision, newest first, ending at the creation.
	name := "flowgraph/first"
	want := []*flowgraph.UpdateFlowgraphRequest{
		{RemoveNodeIds: []string{"tcp"}, RemoveConnectionIds: []string{"forward"}, RemovePlacementNodeIds: []string{"tcp"}},
		{SetPlacements: moved},
		{SetConnections: connections},
		nodes,
		{Name: &name},
	}
	changes := history.GetChanges()
	if history.GetChangelogDisabled() || !history.GetComplete() || len(changes) != len(want) {
		t.Fatalf("history has %d changes, want %d from the creation", len(changes), len(want))
	}
	for i, edit := range want {
		if !changes[i].GetEdit().EqualVT(edit) || changes[i].GetCreated() != (i == len(want)-1) {
			t.Fatalf("revision %d is %v, want %v", i, changes[i].GetEdit(), edit)
		}
		if i != 0 && changes[i].GetSeqno() >= changes[i-1].GetSeqno() {
			t.Fatalf("revision %d is not older than revision %d", i, i-1)
		}
	}

	// Require a limit to return the newest revisions only.
	limited, err := flowgraph.ReadFlowgraphChanges(ctx, read, "flowgraph/first", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.GetChanges()) != 2 || limited.GetComplete() || !limited.GetChanges()[1].EqualVT(changes[1]) {
		t.Fatal("limited history differs from the newest revisions")
	}
}

// TestRestoreFlowgraphRevision restores an earlier revision from the changelog
// as a new revision, preserving both revisions in history and enforcing
// expected_revision and changelog checks.
func TestRestoreFlowgraphRevision(t *testing.T) {
	t.Run("restores earlier body, connections, and placements as new revision", func(t *testing.T) {
		// Start a World with changelog enabled and seed placement targets.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
		engine := tb.Engine
		commit := func(fn func(tx world.Tx) error) {
			t.Helper()
			tx, err := engine.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Discard()
			if err := fn(tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		commit(func(tx world.Tx) error {
			for _, key := range []string{"device/alpha", "device/beta", "actor/first"} {
				obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
					cursor.SetBlock(&s4wave_device.Device{PeerId: key, Label: key}, true)
					return nil
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if key == "device/alpha" || key == "device/beta" {
					if err := world_types.SetObjectType(ctx, tx, key, s4wave_device.DeviceTypeID); err != nil {
						return err
					}
				}
			}
			_, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/restore", Name: "v1"}, "")
			return err
		})

		// Author v1 (nodes, connection, and placements), then edit to v2 (remove tcp + rename).
		var snapV1, snapV2 *flowgraph.FlowgraphSnapshot
		commit(func(tx world.Tx) error {
			req := graphNodes()
			req.SetPlacements = map[string]*flowgraph.FlowgraphPlacements{
				"tcp":   {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/alpha"}}},
				"local": {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/beta"}}},
				"step":  {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR, ObjectKey: "actor/first"}}},
			}
			req.SetConnections = map[string]*flowgraph.FlowgraphConnection{
				"forward": {OutputNode: "tcp", OutputPort: "stream", InputNode: "local", InputPort: "stream"},
			}
			var err error
			snapV1, err = flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/restore", req)
			return err
		})
		commit(func(tx world.Tx) error {
			nameV2 := "v2"
			var err error
			snapV2, err = flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/restore", &flowgraph.UpdateFlowgraphRequest{
				Name:          &nameV2,
				RemoveNodeIds: []string{"tcp"},
			})
			return err
		})

		// Read changelog seqnos and refuse a stale expected_revision restore.
		client := serveGraph(t, tb, "flowgraph/restore")
		histBefore, err := client.ListFlowgraphChanges(ctx, &flowgraph.ListFlowgraphChangesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(histBefore.GetChanges()) != 3 {
			t.Fatalf("history len = %d, want 3", len(histBefore.GetChanges()))
		}
		seqnoV2 := histBefore.GetChanges()[0].GetSeqno()
		seqnoV1 := histBefore.GetChanges()[1].GetSeqno()
		staleResp, err := client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{
			TargetSeqno:      seqnoV1,
			ExpectedRevision: snapV1.GetRevision(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !staleResp.GetStale() || staleResp.GetSnapshot().GetRevision() != snapV2.GetRevision() {
			t.Fatalf("staleResp = %+v, want stale at rev %d", staleResp, snapV2.GetRevision())
		}

		// Restore v1 on top of v2 and verify the restored graph matches v1 as a new revision.
		resp, err := client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{
			TargetSeqno:      seqnoV1,
			ExpectedRevision: snapV2.GetRevision(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if resp.GetStale() || resp.GetRestoredFromSeqno() != seqnoV1 || resp.GetSnapshot().GetRevision() <= snapV2.GetRevision() {
			t.Fatalf("restore resp = %+v, want new rev > %d", resp, snapV2.GetRevision())
		}
		if !resp.GetSnapshot().GetState().EqualVT(snapV1.GetState()) {
			t.Fatalf("restored state = %+v, want %+v", resp.GetSnapshot().GetState(), snapV1.GetState())
		}
		if len(resp.GetSnapshot().GetPlacements()) != len(snapV1.GetPlacements()) {
			t.Fatalf("restored placements = %+v, want %+v", resp.GetSnapshot().GetPlacements(), snapV1.GetPlacements())
		}

		// History must contain the new restore revision plus both v2 and v1.
		histAfter, err := client.ListFlowgraphChanges(ctx, &flowgraph.ListFlowgraphChangesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(histAfter.GetChanges()) != 4 ||
			histAfter.GetChanges()[1].GetSeqno() != seqnoV2 ||
			histAfter.GetChanges()[2].GetSeqno() != seqnoV1 {
			t.Fatalf("histAfter = %+v, want 4 entries preserving v2 and v1", histAfter.GetChanges())
		}
	})

	t.Run("refuses clearly when changelog is disabled", func(t *testing.T) {
		// Default World keeps no changelog; restore returns ErrChangelogDisabled.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		tb := world_testbed.MustDefault(t, ctx)
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/nochangelog", Name: "v1"}, ""); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		// Direct Go API returns ErrChangelogDisabled; SRPC reports the same guidance.
		writeTx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer writeTx.Discard()
		_, err = flowgraph.RestoreFlowgraphRevision(ctx, writeTx, tb.Bus, "", "flowgraph/nochangelog", &flowgraph.RestoreFlowgraphRevisionRequest{
			TargetSeqno: 1,
		})
		writeTx.Discard()
		if !errors.Is(err, flowgraph.ErrChangelogDisabled) {
			t.Fatalf("err = %v, want ErrChangelogDisabled", err)
		}
		client := serveGraph(t, tb, "flowgraph/nochangelog")
		if _, err := client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{TargetSeqno: 1}); err == nil || !strings.Contains(err.Error(), "changelog") {
			t.Fatalf("SRPC err = %v, want changelog error", err)
		}
	})

	t.Run("refuses placement-only revision when graph body was truncated from changelog", func(t *testing.T) {
		// Create the graph while changelog is off, then enable changelog and do a placement-only edit.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		tb := world_testbed.MustDefault(t, ctx)
		commit := func(fn func(tx world.Tx) error) {
			t.Helper()
			tx, err := tb.Engine.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Discard()
			if err := fn(tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		commit(func(tx world.Tx) error {
			for _, key := range []string{"device/alpha", "device/beta", "actor/first", "actor/second"} {
				obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
					cursor.SetBlock(&s4wave_device.Device{PeerId: key, Label: key}, true)
					return nil
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if key == "device/alpha" || key == "device/beta" {
					if err := world_types.SetObjectType(ctx, tx, key, s4wave_device.DeviceTypeID); err != nil {
						return err
					}
				}
			}
			if _, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/truncated", Name: "keep-me"}, ""); err != nil {
				return err
			}
			req := graphNodes()
			req.SetPlacements = map[string]*flowgraph.FlowgraphPlacements{
				"tcp":   {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/alpha"}}},
				"local": {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: "device/beta"}}},
				"step":  {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR, ObjectKey: "actor/first"}}},
			}
			_, err := flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/truncated", req)
			return err
		})

		// Enable the changelog after body creation so only a placement-only revision is retained.
		engVal, _, engRef, err := world.ExLookupWorldEngine(ctx, tb.Bus, true, tb.EngineID, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer engRef.Release()
		cw, ok := engVal.(interface {
			SetChangelogDisabled(context.Context, bool) error
		})
		if !ok {
			t.Fatal("world engine does not support SetChangelogDisabled")
		}
		if err := cw.SetChangelogDisabled(ctx, false); err != nil {
			t.Fatal(err)
		}
		commit(func(tx world.Tx) error {
			_, err := flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/truncated", &flowgraph.UpdateFlowgraphRequest{
				SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
					"step": {Copies: []*flowgraph.FlowgraphPlacement{{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR, ObjectKey: "actor/second"}}},
				},
			})
			return err
		})

		// Restore of that placement-only seqno must refuse without wiping the graph body.
		client := serveGraph(t, tb, "flowgraph/truncated")
		hist, err := client.ListFlowgraphChanges(ctx, &flowgraph.ListFlowgraphChangesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(hist.GetChanges()) != 1 || hist.GetComplete() {
			t.Fatalf("history = %+v, want 1 incomplete placement-only change", hist)
		}
		seqno := hist.GetChanges()[0].GetSeqno()
		_, err = client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{TargetSeqno: seqno})
		if err == nil || !strings.Contains(err.Error(), "no longer retained") {
			t.Fatalf("err = %v, want missing-body error", err)
		}
		after, err := client.GetFlowgraph(ctx, &flowgraph.GetFlowgraphRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(after.GetSnapshot().GetState().GetNodes()) != 3 || after.GetSnapshot().GetState().GetName() != "keep-me" {
			t.Fatalf("graph was modified after refused restore: %+v", after.GetSnapshot().GetState())
		}
	})
}

// TestReadFlowgraphChangesAfterRebuiltRoot checks that a WorldChange_OBJECT_REBUILD
// ends earlier graph history cleanly without reading nil refs, refuses restore
// at or before the rebuild, and allows restoring an ordinary edit after it.
func TestReadFlowgraphChangesAfterRebuiltRoot(t *testing.T) {
	// Start a World with a changelog and seed a flowgraph with one edit.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithChangelog())
	commit := func(fn func(tx world.Tx) error) {
		t.Helper()
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := fn(tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	commit(func(tx world.Tx) error {
		if _, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/rebuilt", Name: "v1"}, ""); err != nil {
			return err
		}
		name := "v2"
		_, err := flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/rebuilt", &flowgraph.UpdateFlowgraphRequest{Name: &name})
		return err
	})

	// Write a rebuilt root for the graph, logging WorldChange_OBJECT_REBUILD.
	var rebuildSeqno uint64
	commit(func(tx world.Tx) error {
		obj, err := world.MustGetObject(ctx, tx, "flowgraph/rebuilt")
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = world.AccessObjectState(world.WithRebuiltRoot(ctx), obj, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(&flowgraph.Flowgraph{Name: "rebuilt-body"}, true)
			return nil
		})
		return err
	})
	read, err := tb.Engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	rebuildSeqno, err = read.GetSeqno(ctx)
	if err != nil {
		read.Discard()
		t.Fatal(err)
	}
	hist, err := flowgraph.ReadFlowgraphChanges(ctx, read, "flowgraph/rebuilt", 0)
	read.Discard()
	if err != nil {
		t.Fatal(err)
	}
	if hist.GetComplete() || len(hist.GetChanges()) != 0 {
		t.Fatalf("history after rebuild = %+v, want incomplete and empty", hist)
	}

	// Restoring the rebuilt seqno itself must fail cleanly without altering the graph.
	client := serveGraph(t, tb, "flowgraph/rebuilt")
	if _, err := client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{TargetSeqno: rebuildSeqno}); err == nil {
		t.Fatal("expected restore of rebuilt seqno to fail")
	}

	// Follow with two ordinary edits and verify the first post-rebuild edit can
	// still be listed and restored.
	for _, name := range []string{"after-1", "after-2"} {
		n := name
		commit(func(tx world.Tx) error {
			_, err := flowgraph.UpdateFlowgraph(ctx, tx, "flowgraph/rebuilt", &flowgraph.UpdateFlowgraphRequest{Name: &n})
			return err
		})
	}
	afterHist, err := client.ListFlowgraphChanges(ctx, &flowgraph.ListFlowgraphChangesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if afterHist.GetComplete() || len(afterHist.GetChanges()) != 2 {
		t.Fatalf("history after post-rebuild edits = %+v, want incomplete with 2 changes", afterHist)
	}
	targetSeqno := afterHist.GetChanges()[1].GetSeqno()
	restored, err := client.RestoreFlowgraphRevision(ctx, &flowgraph.RestoreFlowgraphRevisionRequest{TargetSeqno: targetSeqno})
	if err != nil {
		t.Fatalf("restore post-rebuild revision: %v", err)
	}
	if got := restored.GetSnapshot().GetState().GetName(); got != "after-1" {
		t.Fatalf("restored name = %q, want after-1", got)
	}
}
