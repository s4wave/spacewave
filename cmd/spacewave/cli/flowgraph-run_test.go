//go:build !js

package spacewave_cli

import (
	"context"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/net/peer"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestFlowgraphStandingRun starts a standing run from CLI flags and finds it again.
func TestFlowgraphStandingRun(t *testing.T) {
	// Start a World with Forge operations and an empty graph assigned to a Cluster.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	sender, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	pid := sender.GetPeerID()
	opc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	release, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	err = world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		if _, err := (&flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/test", Name: "test"}).ApplyWorldOp(ctx, nil, tx, pid); err != nil {
			return err
		}
		_, _, err := forge_cluster.CreateCluster(ctx, tx, "cluster/test", "test", pid, pid)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Parse the real command flags and apply its durable transition on the World.
	args := &flowgraphRunArgs{action: "start"}
	app := cli.NewApp()
	app.Flags = args.BuildFlags()
	app.Action = func(c *cli.Context) error {
		return world.ExecTransaction(c.Context, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
			return args.apply(ctx, tx, pid, flowgraph_run.StandingRunKey(args.key))
		})
	}
	command := []string{"spacewave", "--standing", "--flowgraph", "flowgraph/test", "--cluster", "cluster/test"}
	if err := app.RunContext(ctx, command); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, false)
	first, revision, err := flowgraph.ReadFlowgraphRun(ctx, ws, flowgraph_run.StandingRunKey(args.key))
	if err != nil || !first.GetStanding() {
		t.Fatalf("first run = %v, %v", first, err)
	}

	// A second invocation finds the same run without rewriting its Job or revision.
	if err := app.RunContext(ctx, command); err != nil {
		t.Fatal(err)
	}
	second, nextRevision, err := flowgraph.ReadFlowgraphRun(ctx, ws, flowgraph_run.StandingRunKey(args.key))
	if err != nil || !second.EqualVT(first) || nextRevision != revision {
		t.Fatalf("second run = %v, %v", second, err)
	}
}

// TestFlowgraphClearPausedRun parses clear-paused flags and drops matching
// paused branches and arrivals on a standing run.
func TestFlowgraphClearPausedRun(t *testing.T) {
	// Start a World with a standing run holding paused branches and arrivals.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	sender, _, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	pid := sender.GetPeerID()
	opc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	release, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	runKey := flowgraph_run.StandingRunKey("flowgraph/test")
	err = world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		if _, err := (&flowgraph.CreateFlowgraphOp{ObjectKey: "flowgraph/test", Name: "test"}).ApplyWorldOp(ctx, nil, tx, pid); err != nil {
			return err
		}
		if _, _, err := forge_cluster.CreateCluster(ctx, tx, "cluster/test", "test", pid, pid); err != nil {
			return err
		}
		if _, err := flowgraph_run.StandingRun(ctx, tx, pid, "flowgraph/test", "cluster/test", nil); err != nil {
			return err
		}
		obj, found, err := tx.GetObject(ctx, runKey)
		defer world.ReleaseObjectState(obj)
		if err != nil || !found {
			return err
		}
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			run, err := flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
			if err != nil {
				return err
			}
			run.PausedBranches = []*flowgraph.FlowgraphPausedBranch{
				{NodeId: "ci-apply", Key: "", Reason: "durability wait"},
				{NodeId: "scan", Key: "", Reason: "old failure"},
			}
			run.Arrivals = []*flowgraph.FlowgraphArrival{
				{NodeId: "ci-apply", Port: "in"},
				{NodeId: "scan", Port: "in"},
			}
			cursor.SetBlock(run, true)
			return nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Run clear-paused scoped to ci-apply with --drop-arrivals through CLI flag parsing.
	args := &flowgraphRunArgs{action: "clear-paused"}
	app := cli.NewApp()
	app.Flags = args.BuildFlags()
	app.Action = func(c *cli.Context) error {
		return world.ExecTransaction(c.Context, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
			return args.apply(ctx, tx, pid, runKey)
		})
	}
	if err := app.RunContext(ctx, []string{"spacewave", "--node", "ci-apply", "--drop-arrivals"}); err != nil {
		t.Fatal(err)
	}
	if args.clearResult.ClearedBranches != 1 || args.clearResult.DroppedArrivals != 1 {
		t.Fatalf("clearResult = %+v, want {1 1}", args.clearResult)
	}

	// Verify only ci-apply was cleared while scan's paused branch and arrival remain.
	ws := world.NewEngineWorldState(tb.Engine, false)
	got, _, err := flowgraph.ReadFlowgraphRun(ctx, ws, runKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetPausedBranches()) != 1 || got.GetPausedBranches()[0].GetNodeId() != "scan" {
		t.Fatalf("pausedBranches = %+v, want only scan", got.GetPausedBranches())
	}
	if len(got.GetArrivals()) != 1 || got.GetArrivals()[0].GetNodeId() != "scan" {
		t.Fatalf("arrivals = %+v, want only scan", got.GetArrivals())
	}
}

// TestFlowgraphPruneHistoryFlags verifies prune-history flag defaults and parsing.
func TestFlowgraphPruneHistoryFlags(t *testing.T) {
	// Parse explicit --retain and --dry-run flags on the prune-history command.
	args := &flowgraphRunArgs{action: "prune-history"}
	app := cli.NewApp()
	app.Flags = args.BuildFlags()
	app.Action = func(c *cli.Context) error {
		return nil
	}
	if err := app.RunContext(t.Context(), []string{"spacewave", "--retain", "32", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if args.pruneRetain != 32 || !args.pruneDryRun {
		t.Fatalf("parsed flags = retain:%d dry:%v, want retain:32 dry:true", args.pruneRetain, args.pruneDryRun)
	}
}

// TestFlowgraphResumeFlags verifies --approve-effect, --keep-paused,
// --extra-visits, --reuse-capture, --new-capture, and pause --mode parsing.
func TestFlowgraphResumeFlags(t *testing.T) {
	// Parse valid per-Step effect, extra-visit, and capture choices.
	args := &flowgraphRunArgs{action: "resume"}
	app := cli.NewApp()
	app.Flags = args.BuildFlags()
	app.Action = func(c *cli.Context) error { return nil }
	if err := app.RunContext(t.Context(), []string{
		"spacewave",
		"--approve-effect", "charge",
		"--keep-paused", "notify",
		"--extra-visits", "loop=2",
		"--reuse-capture", "camA",
		"--new-capture", "camB",
	}); err != nil {
		t.Fatal(err)
	}
	decisions, extras, captures, err := args.parseResumeChoices()
	if err != nil {
		t.Fatal(err)
	}
	if decisions["charge"] != flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN ||
		decisions["notify"] != flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED ||
		extras["loop"] != 2 ||
		captures["camA"] != flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE ||
		captures["camB"] != flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE {
		t.Fatalf("parsed choices = decisions:%v extras:%v captures:%v", decisions, extras, captures)
	}

	// Reject conflicting effect or capture flags on the same Step.
	conflict := &flowgraphRunArgs{action: "resume"}
	if err := conflict.approveEffects.Set("charge"); err != nil {
		t.Fatal(err)
	}
	if err := conflict.keepPaused.Set("charge"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := conflict.parseResumeChoices(); err == nil {
		t.Fatal("conflicting effect flags succeeded")
	}
	capConflict := &flowgraphRunArgs{action: "resume"}
	if err := capConflict.reuseCaptures.Set("camA"); err != nil {
		t.Fatal(err)
	}
	if err := capConflict.newCaptures.Set("camA"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := capConflict.parseResumeChoices(); err == nil {
		t.Fatal("conflicting capture flags succeeded")
	}

	// Parse valid and invalid pause --mode values.
	if mode, err := parsePauseMode("finish"); err != nil || mode != flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT {
		t.Fatalf("finish mode = %v err=%v", mode, err)
	}
	if mode, err := parsePauseMode("cancel"); err != nil || mode != flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT {
		t.Fatalf("cancel mode = %v err=%v", mode, err)
	}
	if _, err := parsePauseMode("bogus"); err == nil {
		t.Fatal("unknown pause --mode succeeded")
	}
}
