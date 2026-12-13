package flowgraph_run_test

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestRunListWatch lists each started run under its Flowgraph, newest first:
// the watch resets with the empty list, adds a started run, reports its
// settle with a settled time, and reports a cancel made through the Resource.
func TestRunListWatch(t *testing.T) {
	// Serve the graph's Resource with run control.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"a": e.step(nil, [2]string{"yes", "no"}, true, nil),
	}, nil)
	resource := s4wave_flowgraph.NewFlowgraphResource(e.tb.WorldState, e.tb.Engine, e.tb.Bus, e.tb.EngineID, graphKey, "", flowgraph_run.Control{})
	mux := srpc.NewMux()
	if err := s4wave_flowgraph.SRPCRegisterFlowgraphResourceService(mux, resource); err != nil {
		t.Fatal(err)
	}
	client := s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	stream, err := client.WatchFlowgraphRuns(e.ctx, &s4wave_flowgraph.WatchFlowgraphRunsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	recv := func() *s4wave_flowgraph.WatchFlowgraphRunsResponse {
		t.Helper()
		msg, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}

	// The first message resets to the empty list.
	if msg := recv(); msg.GetReset_() == nil || len(msg.GetReset_().GetRuns()) != 0 || msg.GetTotal() != 0 {
		t.Fatalf("first message = %v, want an empty reset", msg)
	}

	// A started run arrives as an upsert with its start time.
	e.startRun()
	msg := recv()
	started := msg.GetUpsert()
	if started.GetRunKey() != runKey || started.GetStartedAt() == nil || started.GetSettledAt() != nil || msg.GetTotal() != 1 {
		t.Fatalf("started upsert = %v", msg)
	}

	// Running it to completion upserts the settled row.
	e.startWorker()
	e.startController()
	for {
		row := recv().GetUpsert()
		if row.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
			continue
		}
		if row.GetSettledAt() == nil || row.GetSettledAt().AsTime().Before(row.GetStartedAt().AsTime()) {
			t.Fatalf("complete row = %v, want settled after start", row)
		}
		break
	}

	// A second run lists first, and a cancel through the Resource settles it.
	const secondKey = "flowgraph-run/second"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartRun(ctx, tx, e.sender, secondKey, graphKey, clusterKey, nil)
	})
	if row := recv().GetUpsert(); row.GetRunKey() != secondKey {
		t.Fatalf("second upsert = %v", row)
	}
	if _, err := client.CancelFlowgraphRun(e.ctx, &s4wave_flowgraph.CancelFlowgraphRunRequest{RunKey: secondKey}); err != nil {
		t.Fatal(err)
	}
	for {
		row := recv().GetUpsert()
		if row.GetRunKey() == secondKey && row.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
			if row.GetSettledAt() == nil {
				t.Fatalf("cancelled row = %v, want a settled time", row)
			}
			break
		}
	}
	list, err := s4wave_flowgraph.ReadRunList(e.ctx, e.tb.WorldState, graphKey, 10)
	if err != nil {
		t.Fatal(err)
	}
	if runs := list.GetRuns(); len(runs) != 2 || runs[0].GetRunKey() != secondKey || runs[1].GetRunKey() != runKey {
		t.Fatalf("run list = %v, want second then first", list)
	}

	// The Resource refuses a run of another graph.
	if _, err := client.CancelFlowgraphRun(e.ctx, &s4wave_flowgraph.CancelFlowgraphRunRequest{RunKey: graphKey}); err == nil {
		t.Fatal("cancel of a non-run object succeeded")
	}
}
