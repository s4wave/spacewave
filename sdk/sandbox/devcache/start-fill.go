package s4wave_sandbox_devcache

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// fillNodeID is the ID of the fill's Step in its Flowgraph.
const fillNodeID = "fill"

// FlowgraphKey returns the key of the Flowgraph that fills the caches of the
// sandbox sandboxKey. Two keys that differ only in a slash share one, which is
// harmless: every fill first gives it its own Step, and a run keeps the graph it
// started with.
func FlowgraphKey(sandboxKey string) string {
	return s4wave_flowgraph.FlowgraphTypeID + "/cache-fill-" + strings.ReplaceAll(sandboxKey, "/", "-")
}

// StartFill starts a run at runKey that fills the caches of the Sandbox object
// sandboxKey in the Space spaceID. It keeps the fill's Flowgraph beside the
// Sandbox and brings it up to date with the Sandbox's spec. Call it in a write
// transaction, then start or approve the run's controller.
//
// Caches belong to one Worker, so a Cluster with several Workers needs the
// placement of the one that will run the Sandbox.
func StartFill(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	runKey, sandboxKey, spaceID, clusterKey string,
	placement *forge_worker.Placement,
) error {
	// Require a Sandbox.
	typeID, err := world_types.GetObjectType(ctx, ws, sandboxKey)
	if err != nil {
		return err
	}
	if typeID != s4wave_sandbox.SandboxTypeID {
		return errors.Errorf("object %q is not a sandbox", sandboxKey)
	}

	// Build the Step from the spec whose caches to fill.
	obj, err := world.MustGetObject(ctx, ws, sandboxKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	sandbox, err := s4wave_world.ReadWorldBlock[s4wave_sandbox.Sandbox](ctx, obj)
	if err != nil {
		return err
	}
	node, err := FillNode(sandbox.GetSpec(), spaceID)
	if err != nil {
		return errors.Wrapf(err, "fill caches of %s", sandboxKey)
	}

	// Create the Flowgraph on the first fill, and give it the current Step.
	graphKey := FlowgraphKey(sandboxKey)
	graph, found, err := ws.GetObject(ctx, graphKey)
	world.ReleaseObjectState(graph)
	if err != nil {
		return err
	}
	if !found {
		create := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "Cache fill: " + sandbox.GetName()}
		if _, err := create.ApplyWorldOp(ctx, nil, ws, sender); err != nil {
			return err
		}
	}
	if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, graphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{fillNodeID: node},
	}); err != nil {
		return err
	}
	return flowgraph_run.StartRun(ctx, ws, sender, runKey, graphKey, clusterKey, placement)
}
