//go:build !js && !tinygo

package space_exec_test

import (
	"context"
	"os"
	"testing"

	"github.com/pkg/errors"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	"github.com/sirupsen/logrus"
)

const (
	// readManifestConfigID selects the test Step that reads a routed manifest.
	readManifestConfigID = "test/read-manifest"
	// setNothingConfigID selects the test Step that succeeds without an output.
	setNothingConfigID = "test/set-nothing"
)

// routedManifest is what the reading Step found behind its manifest input.
type routedManifest struct {
	// snapshot is the input the run delivered.
	snapshot *forge_value.WorldObjectSnapshot
	// manifestID is the plugin ID read from the manifest's block.
	manifestID string
}

// handlerFunc is a Step handler written as a function.
type handlerFunc func(ctx context.Context) error

// Execute calls f.
func (f handlerFunc) Execute(ctx context.Context) error {
	return f(ctx)
}

// readManifestFactory builds the Step that reads its manifest input, reports it
// on found and sets the output port "done".
func readManifestFactory(found chan<- routedManifest) space_exec.HandlerFactory {
	return func(_ context.Context, le *logrus.Entry, _ world.WorldState, handle forge_target.ExecControllerHandle, inputs forge_target.InputMap, _ []byte) (space_exec.Handler, error) {
		return handlerFunc(func(ctx context.Context) error {
			// Resolve the snapshot the run routed to the input port.
			value, err := forge_target.InputValueToValue(inputs["manifest"])
			if err != nil {
				return err
			}
			result := routedManifest{snapshot: value.GetWorldObjectSnapshot()}

			// Read the manifest the snapshot pins.
			err = manifest_world.AccessManifest(ctx, le, handle.AccessStorage, result.snapshot.GetRootRef(),
				func(_ context.Context, _ *bucket_lookup.Cursor, _ *block.Cursor, built *manifest.Manifest, _, _ *unixfs.FSHandle) error {
					result.manifestID = built.GetMeta().GetManifestId()
					return nil
				})
			if err != nil {
				return errors.Wrap(err, "read routed manifest")
			}

			// Report it and choose the output port.
			select {
			case found <- result:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			return handle.SetOutputs(ctx, forge_value.ValueSlice{
				forge_value.NewValueWithWorldObjectSnapshot("done", result.snapshot),
			}, true)
		}), nil
	}
}

// setNothingFactory builds the Step that succeeds without setting an output.
func setNothingFactory(context.Context, *logrus.Entry, world.WorldState, forge_target.ExecControllerHandle, forge_target.InputMap, []byte) (space_exec.Handler, error) {
	return handlerFunc(func(context.Context) error { return nil }), nil
}

// rawConfig is a Step config already encoded as JSON.
type rawConfig string

// MarshalJSONBytes returns the encoded config.
func (c rawConfig) MarshalJSONBytes() []byte {
	return []byte(c)
}

// activationStep builds a Step that runs target with activation ports.
func activationStep(target *forge_target.Target, inputs, outputs []string) *s4wave_flowgraph.FlowgraphNode {
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId:       s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: target}},
	}
	for _, name := range inputs {
		node.Ports = append(node.Ports, actPort(name, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	for _, name := range outputs {
		node.Ports = append(node.Ports, actPort(name, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT))
	}
	return node
}

// TestBuildPluginRoutesManifest runs the production build Step in a Flowgraph
// and routes its manifest to two Steps. One reads the manifest at the revision
// the World holds. The other sets nothing, which still pauses the run.
func TestBuildPluginRoutesManifest(t *testing.T) {
	// Register the two test Steps beside the production handlers.
	t.Setenv("PATH", t.TempDir())
	e := newFlowgraphTestEnv(t, nil)
	found := make(chan routedManifest, 1)
	steps := space_exec.NewRegistry()
	steps.Register(readManifestConfigID, readManifestFactory(found))
	steps.Register(setNothingConfigID, setNothingFactory)
	for _, factory := range space_exec.BridgeFactories(steps) {
		e.tb.StaticResolver.AddFactory(factory)
	}

	// Write a two-file Space app and pin it as the build's source.
	const sourceKey = "apps/colors"
	e.initUnixFS(sourceKey)
	files := make(map[string]string)
	for _, name := range []string{"app.ts", "view.tsx"} {
		data, err := os.ReadFile("../../../plugin/colors/" + name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	e.writeUnixFSFiles(sourceKey, files)
	sourceObj, err := world.MustGetObject(e.ctx, e.tb.WorldState, sourceKey)
	defer world.ReleaseObjectState(sourceObj)
	if err != nil {
		t.Fatal(err)
	}
	source, err := forge_value.NewWorldObjectSnapshot(e.ctx, sourceObj, e.tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}

	// Connect the build's manifest to the reader and to the silent Step.
	build := jsonTarget(space_exec.BuildPluginConfigID, rawConfig(`{"manifest_id":"colors","platform_id":"js","milli_cpu":1000,"memory_bytes":1073741824}`), "manifest", false)
	build.Inputs = []*forge_target.Input{{
		Name:      "source",
		InputType: forge_target.InputType_InputType_VALUE,
		Value:     forge_value.NewValueWithWorldObjectSnapshot("source", source),
	}}
	graph := &s4wave_flowgraph.Flowgraph{
		Name: "build and read",
		Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"build":  activationStep(build, nil, []string{"manifest"}),
			"read":   activationStep(jsonTarget(readManifestConfigID, rawConfig("{}"), "done", false), []string{"manifest"}, []string{"done"}),
			"silent": activationStep(jsonTarget(setNothingConfigID, rawConfig("{}"), "done", false), []string{"manifest"}, []string{"done"}),
		},
		Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"read":   {OutputNode: "build", OutputPort: "manifest", InputNode: "read", InputPort: "manifest"},
			"silent": {OutputNode: "build", OutputPort: "manifest", InputNode: "silent", InputPort: "manifest"},
		},
	}

	// Store the graph and run it once.
	const graphKey, runKey = "flowgraph/build", "flowgraph-run/build"
	if err := world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, graphKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(graph, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, tx, graphKey, s4wave_flowgraph.FlowgraphTypeID); err != nil {
			return err
		}
		return flowgraph_run.StartRun(ctx, tx, e.sender, runKey, graphKey, "cluster/1", nil)
	}); err != nil {
		t.Fatal(err)
	}
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, runKey))
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()

	// Require the run to stop at the Step that set nothing. A manifest the run
	// took for unset would stop it at the build instead.
	var run *s4wave_flowgraph.FlowgraphRun
	e.waitFor("the run to pause", func() bool {
		run = e.readRun(runKey)
		return run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
	})
	if run.GetPausedNode() != "silent" || run.GetPauseReason() != "step set 0 output ports, want one" {
		t.Fatalf("paused at %q: %q", run.GetPausedNode(), run.GetPauseReason())
	}

	// Require the reader to receive the manifest the World holds.
	var routed routedManifest
	select {
	case routed = <-found:
	case <-e.ctx.Done():
		t.Fatal("the manifest never reached the reader")
	}
	rev, exists, err := world.GetObjectRev(e.ctx, e.tb.WorldState, routed.snapshot.GetKey())
	if err != nil {
		t.Fatal(err)
	}
	if !exists || rev == 0 || routed.snapshot.GetRev() != rev || routed.manifestID != "colors" {
		t.Fatalf("routed %q at revision %d, manifest %q; the World holds revision %d", routed.snapshot.GetKey(), routed.snapshot.GetRev(), routed.manifestID, rev)
	}
}

// _ is a type assertion.
var _ space_exec.Handler = handlerFunc(nil)
