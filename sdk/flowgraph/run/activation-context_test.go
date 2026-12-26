package flowgraph_run

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/forge/testbed"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestActivationContextPersistsAcrossRetriedAdvance verifies that retrying an
// ExecTransaction carrying advance persists the FlowgraphActivationContext
// block in the World store and restores it cleanly from the Task input.
func TestActivationContextPersistsAcrossRetriedAdvance(t *testing.T) {
	// Start a Forge testbed with a Cluster for the standing run.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Create the Cluster, Flowgraph, and standing run with one ready event.
	const (
		clusterKey = "cluster/act-ctx"
		graphKey   = "flowgraph/act-ctx"
		sourceID   = "src"
		stepID     = "step"
		eventKey   = "event/act-ctx"
	)
	sender := tb.Volume.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "cluster", sender, sender); err != nil {
		t.Fatal(err)
	}
	var runKey string
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "act-ctx"}
		if _, err := op.ApplyWorldOp(ctx, nil, tx, sender); err != nil {
			return err
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, graphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				sourceID: {
					TypeId: "test/event-source",
					Ports: []*s4wave_flowgraph.FlowgraphPort{{
						Name:      "events",
						Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
						TypeId:    "activation",
					}},
				},
				stepID: {
					TypeId: s4wave_flowgraph.StepNodeTypeID,
					Ports: []*s4wave_flowgraph.FlowgraphPort{
						{Name: "in", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: "activation"},
						{Name: "out", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
					},
					StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
						Step: &s4wave_flowgraph.FlowgraphStep{
							Keyed: true,
							Target: &forge_target.Target{
								Inputs: []*forge_target.Input{{Name: "in", InputType: forge_target.InputType_InputType_ALIAS}},
								Exec:   &forge_target.Exec{Disable: true},
							},
						},
					},
				},
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"src-step": {
					OutputNode: sourceID,
					OutputPort: "events",
					InputNode:  stepID,
					InputPort:  "in",
				},
			},
		}); err != nil {
			return err
		}
		evObj, _, err := world.CreateWorldObject(ctx, tx, eventKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphVisits{}, true)
			return nil
		})
		world.ReleaseObjectState(evObj)
		if err != nil {
			return err
		}
		runKey, err = StandingRun(ctx, tx, sender, graphKey, clusterKey, nil)
		if err != nil {
			return err
		}
		_, err = DeliverEvents(ctx, tx, runKey, &DeliverEventsRequest{
			NodeId:     sourceID,
			NextCursor: []byte("1"),
			Events: []*DeliveredEvent{{
				EventId:   "e1",
				Port:      "events",
				ObjectKey: eventKey,
				Key:       "branch-k",
			}},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Run advance inside ExecTransaction and force a supersession retry on attempt 1.
	var attempts atomic.Int32
	var running []string
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		var err error
		running, err = advance(ctx, tx, runKey)
		if err != nil {
			return err
		}
		if attempts.Add(1) == 1 {
			return world.ErrSuperseded
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if len(running) != 1 {
		t.Fatalf("running tasks = %v, want 1", running)
	}

	// Read the created Task and verify its activation context block is stored and decodable.
	taskKey := running[0]
	task, err := forge_task.LookupTaskBody(ctx, tb.WorldState, taskKey)
	if err != nil {
		t.Fatal(err)
	}
	ctxVal, idx := task.GetValueSet().LookupInput(s4wave_flowgraph.ActivationContextInputName)
	if idx < 0 || ctxVal.GetBlockRef().GetEmpty() {
		t.Fatalf("task %s missing activation context input: %+v", taskKey, task.GetValueSet())
	}

	// Restore the activation context block from World storage and verify every field.
	var restored *s4wave_flowgraph.FlowgraphActivationContext
	_, err = world.AccessObject(ctx, tb.WorldState.AccessWorldState, &bucket.ObjectRef{RootRef: ctxVal.GetBlockRef()}, func(cursor *block.Cursor) error {
		var err error
		restored, err = block.UnmarshalBlock[s4wave_flowgraph.FlowgraphActivationContext](ctx, cursor)
		return err
	})
	if err != nil {
		t.Fatalf("restore activation context block %s: %v", ctxVal.GetBlockRef().MarshalString(), err)
	}
	if restored.GetRunKey() != runKey || restored.GetActivationId() != taskKey || restored.GetKey() != "branch-k" {
		t.Fatalf("restored activation context = %+v, want run=%s task=%s key=branch-k", restored, runKey, taskKey)
	}
}
