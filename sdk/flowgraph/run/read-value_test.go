package flowgraph_run_test

import (
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestWatchValue follows the value on a connection through the Resource, from
// an idle cable to the output the second Step consumed.
func TestWatchValue(t *testing.T) {
	// Serve a graph of two joined Steps that share one input.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"a": e.step(nil, [2]string{"done", "none"}, true, nil),
		"b": e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"a-b":  connect("a", "done", "b", "in"),
		"none": connect("a", "none", "b", "in"),
	})
	serve := func(graph string) s4wave_flowgraph.SRPCFlowgraphResourceServiceClient {
		resource := s4wave_flowgraph.NewFlowgraphResource(e.tb.WorldState, e.tb.Engine, e.tb.Bus, e.tb.EngineID, graph, "", flowgraph_run.Control{})
		mux := srpc.NewMux()
		if err := s4wave_flowgraph.SRPCRegisterFlowgraphResourceService(mux, resource); err != nil {
			t.Fatal(err)
		}
		return s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	}
	watch := func(graph, connectionID string) (s4wave_flowgraph.SRPCFlowgraphResourceService_WatchFlowgraphValueClient, *s4wave_flowgraph.WatchFlowgraphValueResponse, error) {
		stream, err := serve(graph).WatchFlowgraphValue(e.ctx, &s4wave_flowgraph.WatchFlowgraphValueRequest{RunKey: runKey, ConnectionId: connectionID})
		if err != nil {
			return nil, nil, err
		}
		value, err := stream.Recv()
		return stream, value, err
	}

	// Before the first Step ends, the cable carries nothing.
	e.startRun()
	stream, value, err := watch(graphKey, "a-b")
	if err != nil || value.GetState() != s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_NONE {
		t.Fatalf("idle cable = %v, %v; want no value", value, err)
	}

	// The run completes while nothing reads the open stream, so an idle viewer
	// holds up no Step.
	e.startWorker()
	e.startController()
	run := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)

	// The stream then arrives at what the second Step consumed.
	for value.GetState() != s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_CONSUMED {
		if value, err = stream.Recv(); err != nil {
			t.Fatal(err)
		}
	}
	if value.GetTaskKey() != run.GetActivations()[0].GetTaskKey() {
		t.Fatalf("consumed value = %v, want the output of %s", value, run.GetActivations()[0].GetTaskKey())
	}
	if value.GetData() && uint64(len(value.GetPreview())) != value.GetSize() {
		t.Fatalf("preview has %d of %d bytes", len(value.GetPreview()), value.GetSize())
	}

	// The cable from the output the first Step did not choose stays empty,
	// although it feeds the same input.
	if _, value, err := watch(graphKey, "none"); err != nil || value.GetState() != s4wave_flowgraph.FlowgraphValueState_FLOWGRAPH_VALUE_STATE_NONE {
		t.Fatalf("unused cable = %v, %v; want no value", value, err)
	}

	// A run of another graph and an absent cable are refused.
	if _, _, err := watch(graphKey, "absent"); err == nil {
		t.Fatal("read a value on a connection the graph lacks")
	}
	if _, _, err := watch("flowgraph/other", "a-b"); err == nil {
		t.Fatal("another graph's resource read this run's value")
	}
}
