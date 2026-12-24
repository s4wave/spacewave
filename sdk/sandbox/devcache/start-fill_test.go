package s4wave_sandbox_devcache

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
)

// TestStartFill checks that a fill runs the Sandbox's current spec, that a second
// fill reuses the Flowgraph, and that a missing Sandbox starts nothing.
func TestStartFill(t *testing.T) {
	// Create a Cluster and a Sandbox.
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(tb.Engine, true)
	sender := tb.Volume.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, ws, "cluster/dev", "dev", sender, sender); err != nil {
		t.Fatal(err)
	}
	session := newSession(t)
	create := s4wave_sandbox.NewCreateSandboxOp("sandbox/dev", "Dev", session, "", time.Unix(1, 0))
	if _, err := create.ApplyWorldOp(ctx, nil, ws, sender); err != nil {
		t.Fatal(err)
	}

	// Fill twice.
	for _, runKey := range []string{"run/1", "run/2"} {
		if err := StartFill(ctx, ws, sender, runKey, "sandbox/dev", "space-1", "cluster/dev", nil); err != nil {
			t.Fatal(err)
		}
		run, _, err := s4wave_flowgraph.ReadFlowgraphRun(ctx, ws, runKey)
		if err != nil {
			t.Fatal(err)
		}
		if run.GetFlowgraphKey() != "flowgraph/cache-fill-sandbox-dev" || run.GetClusterKey() != "cluster/dev" || len(run.GetArrivals()) != 1 {
			t.Errorf("run = %v", run)
		}
	}

	// Read back the Task the run executes.
	graph, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, FlowgraphKey("sandbox/dev"))
	if err != nil {
		t.Fatal(err)
	}
	conf := &forge_lib_sandbox.Config{}
	target := graph.GetState().GetNodes()[fillNodeID].GetStep().GetTarget()
	if err := conf.UnmarshalVT(target.GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	if want, err := FillSpec(session); err != nil || !conf.GetSpec().EqualVT(want) {
		t.Errorf("fill spec = %v, %v", conf.GetSpec(), err)
	}

	// Refuse a key that holds no Sandbox.
	if err := StartFill(ctx, ws, sender, "run/3", "cluster/dev", "space-1", "cluster/dev", nil); err == nil {
		t.Error("filled the caches of a Cluster")
	}
}
