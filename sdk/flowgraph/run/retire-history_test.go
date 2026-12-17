package flowgraph_run_test

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_task "github.com/s4wave/spacewave/forge/task"
	identity_world "github.com/s4wave/spacewave/identity/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestStandingRunRetiresCompletedTasks checks that routed activation Tasks and
// pre-existing unretired completed Tasks of a standing run lose their worker
// keypair assignment edges while retaining their Job links and results.
func TestStandingRunRetiresCompletedTasks(t *testing.T) {
	// Create a standing graph with one Step fed by an event source.
	e := newEnv(t)
	source := &s4wave_flowgraph.FlowgraphNode{
		TypeId: "test/event-source",
		Ports:  []*s4wave_flowgraph.FlowgraphPort{port("events", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
	}
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: source,
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, eventObjectKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphVisits{}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	})

	// Run one activation through the standing run controller and stop it.
	key := e.standingRun()
	e.startWorker()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	if result := e.deliverStanding("", "c1", event("e1", "")); result != flowgraph_run.DeliverEventsResult_DELIVER_EVENTS_RESULT_DELIVERED {
		t.Fatalf("delivery = %s", result)
	}
	e.waitFor("standing activation routed", func() bool {
		run := e.readStanding()
		return run.GetVisits()["a"].GetCount() == 1 && len(run.GetActivations()) == 0
	})
	ref.Release()

	// Verify the routed Task carries the retirement marker and lost its worker keypair link.
	jobKey := flowgraph_run.JobKey(key)
	taskKeys, err := forge_job.ListJobTasks(e.ctx, e.tb.WorldState, jobKey)
	if err != nil || len(taskKeys) != 1 {
		t.Fatalf("ListJobTasks = %v, %v; want 1 task", taskKeys, err)
	}
	taskKey := taskKeys[0]
	retiredQuad := world.NewGraphQuadWithKeys(taskKey, forge_task.PredObjectRetired.String(), taskKey, "")
	quads, err := e.tb.WorldState.LookupGraphQuads(e.ctx, retiredQuad, 1)
	if err != nil || len(quads) != 1 {
		t.Fatalf("routed task retirement quads = %v, %v; want 1", quads, err)
	}
	kpLinks, err := e.tb.WorldState.LookupGraphQuads(e.ctx, identity_world.NewObjectToKeypairQuad(taskKey, ""), 0)
	if err != nil || len(kpLinks) != 0 {
		t.Fatalf("routed task keypair links = %v, %v; want 0", kpLinks, err)
	}

	// Simulate an unretired historical Task by clearing its retirement marker
	// and restoring a keypair assignment edge, then restart the controller.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if err := tx.DeleteGraphQuad(ctx, retiredQuad); err != nil {
			return err
		}
		_, _, err := identity_world.LinkObjectToKeypair(ctx, tx, e.sender, taskKey, e.sender, "", nil)
		return err
	})
	_, ref2, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref2.Release)

	// Wait for the background history retirement pass to detach the keypair edge.
	e.waitFor("historical task retired", func() bool {
		quads, err := e.tb.WorldState.LookupGraphQuads(e.ctx, retiredQuad, 1)
		if err != nil || len(quads) == 0 {
			return false
		}
		links, err := e.tb.WorldState.LookupGraphQuads(e.ctx, identity_world.NewObjectToKeypairQuad(taskKey, ""), 0)
		return err == nil && len(links) == 0
	})
}
