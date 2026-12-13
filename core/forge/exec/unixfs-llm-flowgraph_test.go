package space_exec_test

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	configset "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/controllerbus/directive"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	resource_unixfs "github.com/s4wave/spacewave/core/resource/unixfs"
	"github.com/s4wave/spacewave/db/block"
	unixfs_sdk "github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_llm "github.com/s4wave/spacewave/sdk/flowgraph/llm"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// unixfsObjectTypeController resolves LookupObjectType and
// LookupObjectTypeMetadata for unixfs/fs-node on the testbed bus so
// Flowgraph's eventSourceWatcher sees BOUND and opens FSHandleResource.
type unixfsObjectTypeController struct{}

// GetControllerInfo returns controller metadata for unixfsObjectTypeController.
func (unixfsObjectTypeController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/unixfs-objecttype", controller.Version{}, "unixfs object type for flowgraph tests")
}

// Execute keeps the controller running until ctx ends.
func (unixfsObjectTypeController) Execute(context.Context) error { return nil }

// HandleDirective resolves unixfs/fs-node object type and metadata lookups.
func (unixfsObjectTypeController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	switch dir := di.GetDirective().(type) {
	case s4wave_objecttype_registry.LookupObjectTypeMetadata:
		if dir.LookupObjectTypeMetadataTypeID() != s4wave_unixfs_world.UnixFSTypeID {
			return nil, nil
		}
		meta := &s4wave_objecttype_registry.ObjectTypeMetadata{
			DisplayName: "UnixFS",
			Ports: []*s4wave_objecttype_registry.ObjectTypePort{
				{Name: "event", Direction: s4wave_objecttype_registry.ObjectTypePortDirection_OBJECT_TYPE_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
			},
		}
		return directive.R(directive.NewValueResolver([]s4wave_objecttype_registry.LookupObjectTypeMetadataValue{meta}), nil)
	case objecttype.LookupObjectType:
		if dir.LookupObjectTypeID() != s4wave_unixfs_world.UnixFSTypeID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]objecttype.LookupObjectTypeValue{s4wave_unixfs_world.UnixFSType}), nil)
	}
	return nil, nil
}

// Close releases controller resources.
func (unixfsObjectTypeController) Close() error { return nil }

// flowgraphTestEnv holds a live Spacewave Forge + Flowgraph + UnixFS testbed.
type flowgraphTestEnv struct {
	t            *testing.T
	ctx          context.Context
	tb           *testbed.Testbed
	sender       peer.ID
	workerPeerID peer.ID
}

// newFlowgraphTestEnv boots a real Forge Cluster, Worker, UnixFS ObjectType,
// space_exec handlers, and Flowgraph run controller factory.
func newFlowgraphTestEnv(t *testing.T, completer flowgraph_llm.Completer) *flowgraphTestEnv {
	// Start the default Forge/World testbed.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register Flowgraph run controller, space_exec handlers, and our LLM completer.
	tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(tb.Bus))
	reg := space_exec.NewDefaultRegistryWithBus(tb.Bus)
	reg.Register(flowgraph_llm.ConfigID, space_exec.NewLlmTransformHandler(completer))
	for _, f := range space_exec.BridgeFactories(reg) {
		tb.StaticResolver.AddFactory(f)
	}

	// Register Forge + UnixFS World ops and the UnixFS ObjectType controller.
	forgeOpc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	releaseForgeOps, err := tb.Bus.AddController(ctx, forgeOpc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseForgeOps)
	unixfsOpc := world.NewLookupOpController("unixfs-ops", tb.EngineID, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp)
	releaseUnixfsOps, err := tb.Bus.AddController(ctx, unixfsOpc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseUnixfsOps)
	releaseOT, err := tb.Bus.AddController(ctx, unixfsObjectTypeController{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOT)

	// Create and start one Forge Cluster and Worker.
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePeer)
	sender := tb.Volume.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, "cluster/1", "test-cluster", workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, "worker/1", "test-worker", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, "cluster/1", "worker/1", sender); err != nil {
		t.Fatal(err)
	}
	_, clusterRef, err := cluster_controller.StartControllerWithConfig(ctx, tb.Bus, cluster_controller.NewConfig(tb.EngineID, "cluster/1", workerPeer.GetPeerID()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clusterRef.Release)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, tb.Bus, worker_controller.NewConfig(tb.EngineID, "worker/1", workerPeer.GetPeerID(), true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workerRef.Release)

	return &flowgraphTestEnv{
		t:            t,
		ctx:          ctx,
		tb:           tb,
		sender:       sender,
		workerPeerID: workerPeer.GetPeerID(),
	}
}

// initUnixFS initializes a new unixfs/fs-node World object at objKey.
func (e *flowgraphTestEnv) initUnixFS(objKey string) {
	e.t.Helper()
	if _, _, err := unixfs_world.FsInit(
		e.ctx,
		e.tb.WorldState,
		e.sender,
		objKey,
		unixfs_world.FSType_FSType_FS_NODE,
		nil,
		true,
		time.Now(),
	); err != nil {
		e.t.Fatalf("FsInit %q: %v", objKey, err)
	}
}

// writeUnixFSFiles atomically writes relPath -> content into objKey via BatchFSWriter.
func (e *flowgraphTestEnv) writeUnixFSFiles(objKey string, files map[string]string) {
	// Stage parent directories and files into one BatchFSWriter commit.
	e.t.Helper()
	bw := unixfs_world.NewBatchFSWriter(e.tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, e.sender)
	defer bw.Release()
	now := time.Now()
	addedDirs := make(map[string]bool)
	for relPath, content := range files {
		dir, base := path.Split(relPath)
		var parent []string
		if trimmed := strings.Trim(dir, "/"); trimmed != "" {
			parent = strings.Split(trimmed, "/")
			for i := range parent {
				key := strings.Join(parent[:i+1], "/")
				if addedDirs[key] {
					continue
				}
				addedDirs[key] = true
				if err := bw.AddDir(e.ctx, parent[:i], parent[i], 0o755, now); err != nil {
					e.t.Fatalf("AddDir %q: %v", key, err)
				}
			}
		}
		if err := bw.AddFile(
			e.ctx,
			parent,
			base,
			unixfs_sdk.NewFSCursorNodeType_File(),
			int64(len(content)),
			bytes.NewReader([]byte(content)),
			0o644,
			now,
		); err != nil {
			e.t.Fatalf("AddFile %q: %v", relPath, err)
		}
	}
	if err := bw.Commit(e.ctx); err != nil {
		e.t.Fatalf("BatchFSWriter Commit %q: %v", objKey, err)
	}
}

// readUnixFSFile reads relPath from a UnixFS World object, returning ("", false) when absent.
func (e *flowgraphTestEnv) readUnixFSFile(objKey, relPath string) (string, bool) {
	// Check whether the UnixFS World object exists first.
	e.t.Helper()
	has, err := e.tb.WorldState.HasObject(e.ctx, objKey)
	if err != nil || !has {
		return "", false
	}
	fsCursor := unixfs_world.NewFSCursor(e.tb.Logger, e.tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, nil, false)
	defer fsCursor.Release()
	fsh, err := unixfs_sdk.NewFSHandle(fsCursor)
	if err != nil {
		return "", false
	}
	defer fsh.Release()
	fh, _, err := fsh.LookupPath(e.ctx, relPath)
	if err != nil {
		return "", false
	}
	defer fh.Release()
	buf := make([]byte, 64*1024)
	n, _ := fh.ReadAt(e.ctx, 0, buf)
	return string(buf[:n]), true
}

// saveGraph persists graph at graphKey and creates+starts its standing run.
func (e *flowgraphTestEnv) startStandingGraph(graphKey string, graph *s4wave_flowgraph.Flowgraph) string {
	// Store the Flowgraph World object.
	e.t.Helper()
	if err := world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, graphKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(graph, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, tx, graphKey, s4wave_flowgraph.FlowgraphTypeID)
	}); err != nil {
		e.t.Fatalf("create graph %q: %v", graphKey, err)
	}

	// Create and start the standing run controller.
	var runKey string
	if err := world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		var err error
		runKey, err = flowgraph_run.StandingRun(ctx, tx, e.sender, graphKey, "cluster/1", nil)
		return err
	}); err != nil {
		e.t.Fatalf("StandingRun %q: %v", graphKey, err)
	}
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, runKey))
	if err != nil {
		e.t.Fatalf("start run controller: %v", err)
	}
	e.t.Cleanup(ref.Release)
	return runKey
}

// readRun fetches the current FlowgraphRun body.
func (e *flowgraphTestEnv) readRun(runKey string) *s4wave_flowgraph.FlowgraphRun {
	e.t.Helper()
	run, err := world.LookupObjectBody[s4wave_flowgraph.FlowgraphRun](e.ctx, e.tb.WorldState, runKey)
	if err != nil {
		e.t.Fatalf("readRun %q: %v", runKey, err)
	}
	return run
}

// waitFor polls cond until true or timeout elapses.
func (e *flowgraphTestEnv) waitFor(desc string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s", desc)
}

// jsonTarget builds a Forge Target executing configID with JSON config and ReuseOutputs.
func jsonTarget(configID string, cfg interface{ MarshalJSONBytes() []byte }, outputPort string, reuseOutputs bool) *forge_target.Target {
	return &forge_target.Target{
		Outputs: []*forge_target.Output{
			{Name: outputPort, OutputType: forge_target.OutputType_OutputType_EXEC, ExecOutput: outputPort},
		},
		Exec: &forge_target.Exec{
			Controller: &configset.ControllerConfig{
				Id:     configID,
				Config: cfg.MarshalJSONBytes(),
			},
			ReuseOutputs: reuseOutputs,
		},
	}
}

// actPort builds an activation-typed FlowgraphPort.
func actPort(name string, dir s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphPort {
	return &s4wave_flowgraph.FlowgraphPort{
		Name:      name,
		Direction: dir,
		TypeId:    "activation",
	}
}

// TestUnixfsLlmFlowgraphDerivedObjectSink verifies the canonical Spacewave
// reactive pipeline (EventSource -> extract-file -> llm-summarize ->
// llm-render-html + unixfs-pack -> ObjectSink) including reuse_outputs caching
// and manual generation re-roll.
func TestUnixfsLlmFlowgraphDerivedObjectSink(t *testing.T) {
	// Set up a deterministic mock LLM provider counting calls per stage.
	var summarizeCalls, renderCalls atomic.Int32
	completer := flowgraph_llm.CompleterFunc(func(_ context.Context, req *flowgraph_llm.CompleteRequest) (*flowgraph_llm.CompleteResponse, error) {
		switch req.Config.GetPrompt() {
		case "summarize":
			n := summarizeCalls.Add(1)
			return &flowgraph_llm.CompleteResponse{
				Output: []byte(fmt.Sprintf("- summary#%d: %s", n, strings.TrimSpace(string(req.Inputs["doc"])))),
				Spend:  5,
			}, nil
		case "render-html":
			renderCalls.Add(1)
			return &flowgraph_llm.CompleteResponse{
				Output: []byte(fmt.Sprintf("<html><body>gen=%d %s</body></html>", req.Config.GetGeneration(), strings.TrimSpace(string(req.Inputs["summary"])))),
				Spend:  5,
			}, nil
		default:
			return nil, fmt.Errorf("unexpected prompt %q", req.Config.GetPrompt())
		}
	})
	e := newFlowgraphTestEnv(t, completer)

	// Initialize the source UnixFS with an initial .org document.
	const sourceFS = "fs/source"
	const outputFS = "fs/output"
	e.initUnixFS(sourceFS)
	e.writeUnixFSFiles(sourceFS, map[string]string{"doc.org": "* v1\nhello world"})

	// Build the four-Step reactive Flowgraph feeding ObjectSink(fs/output).
	buildGraph := func(renderGen uint64) *s4wave_flowgraph.Flowgraph {
		sumTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{
			Prompt:     "summarize",
			Model:      "mock-model",
			InputNames: []string{"doc"},
			OutputPort: "summary",
		}, true)
		if err != nil {
			t.Fatal(err)
		}
		htmlTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{
			Prompt:     "render-html",
			Model:      "mock-model",
			InputNames: []string{"summary"},
			OutputPort: "html",
			Generation: renderGen,
		}, true)
		if err != nil {
			t.Fatal(err)
		}
		return &s4wave_flowgraph.Flowgraph{
			Name: "Org to Summary and HTML",
			Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"src": {
					TypeId:     s4wave_flowgraph.EventSourceNodeTypeID,
					ObjectKey:  sourceFS,
					Parameters: map[string]string{resource_unixfs.EventSourceGlobParameter: "**/*.org"},
					Ports:      []*s4wave_flowgraph.FlowgraphPort{actPort("event", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
				},
				"extract": {
					TypeId: s4wave_flowgraph.StepNodeTypeID,
					Ports: []*s4wave_flowgraph.FlowgraphPort{
						actPort("in", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
						actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
					},
					StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
						Target: jsonTarget(space_exec.UnixfsExtractFileConfigID, space_exec.UnixfsExtractFileConfig{
							Input:    "in",
							FilePath: "doc.org",
							Output:   "doc",
						}, "doc", true),
					}},
				},
				"summarize": {
					TypeId: s4wave_flowgraph.StepNodeTypeID,
					Ports: []*s4wave_flowgraph.FlowgraphPort{
						actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
						actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
					},
					StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: sumTarget}},
				},
				"render": {
					TypeId: s4wave_flowgraph.StepNodeTypeID,
					Ports: []*s4wave_flowgraph.FlowgraphPort{
						actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
						actPort("html", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
					},
					StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: htmlTarget}},
				},
				"pack": {
					TypeId: s4wave_flowgraph.StepNodeTypeID,
					Ports: []*s4wave_flowgraph.FlowgraphPort{
						actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
						actPort("html", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
						actPort("tree", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
					},
					StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
						Target: jsonTarget(space_exec.UnixfsPackConfigID, space_exec.UnixfsPackConfig{
							Files:  map[string]string{"summary.md": "summary", "index.html": "html"},
							Output: "tree",
						}, "tree", true),
					}},
				},
				"sink": {
					TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
					ObjectKey:  outputFS,
					Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: s4wave_unixfs_world.UnixFSTypeID},
					Ports:      []*s4wave_flowgraph.FlowgraphPort{actPort("state", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)},
				},
			},
			Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"c1": {OutputNode: "src", OutputPort: "event", InputNode: "extract", InputPort: "in"},
				"c2": {OutputNode: "extract", OutputPort: "doc", InputNode: "summarize", InputPort: "doc"},
				"c3": {OutputNode: "summarize", OutputPort: "summary", InputNode: "render", InputPort: "summary"},
				"c4": {OutputNode: "summarize", OutputPort: "summary", InputNode: "pack", InputPort: "summary"},
				"c5": {OutputNode: "render", OutputPort: "html", InputNode: "pack", InputPort: "html"},
				"c6": {OutputNode: "pack", OutputPort: "tree", InputNode: "sink", InputPort: "state"},
			},
		}
	}

	// Start the standing run and verify initial outputs land in fs/output.
	runKey := e.startStandingGraph("flowgraph/doc-pipe", buildGraph(0))
	e.waitFor("initial fs/output publication", func() bool {
		run := e.readRun(runKey)
		return run.GetVisits()["pack"].GetCount() == 1 && len(run.GetActivations()) == 0
	})
	sum1, ok := e.readUnixFSFile(outputFS, "summary.md")
	if !ok || !strings.Contains(sum1, "v1") {
		t.Fatalf("initial summary.md = (%q, %v), want v1", sum1, ok)
	}
	html1, ok := e.readUnixFSFile(outputFS, "index.html")
	if !ok || !strings.Contains(html1, "gen=0") {
		t.Fatalf("initial index.html = (%q, %v), want gen=0", html1, ok)
	}
	if summarizeCalls.Load() != 1 || renderCalls.Load() != 1 {
		t.Fatalf("calls = (%d, %d), want (1, 1)", summarizeCalls.Load(), renderCalls.Load())
	}

	// Edit an unrelated file; zero events or LLM calls should occur.
	e.writeUnixFSFiles(sourceFS, map[string]string{"README.md": "unrelated"})
	time.Sleep(300 * time.Millisecond)
	if summarizeCalls.Load() != 1 || renderCalls.Load() != 1 {
		t.Fatalf("unrelated edit triggered LLM calls: (%d, %d)", summarizeCalls.Load(), renderCalls.Load())
	}

	// Edit doc.org in place; both LLM Steps run and update fs/output atomically.
	e.writeUnixFSFiles(sourceFS, map[string]string{"doc.org": "* v2\nupdated"})
	e.waitFor("v2 fs/output publication", func() bool {
		run := e.readRun(runKey)
		return run.GetVisits()["pack"].GetCount() == 2 && len(run.GetActivations()) == 0
	})
	sum2, _ := e.readUnixFSFile(outputFS, "summary.md")
	if !strings.Contains(sum2, "v2") {
		t.Fatalf("v2 summary.md = %q, want v2", sum2)
	}
	if summarizeCalls.Load() != 2 || renderCalls.Load() != 2 {
		t.Fatalf("calls after v2 = (%d, %d), want (2, 2)", summarizeCalls.Load(), renderCalls.Load())
	}

	// Start a second standing graph with render generation=1: summarize hits
	// Forge reuse_outputs cache (stays 2) while render re-rolls (becomes 3).
	runKey2 := e.startStandingGraph("flowgraph/doc-pipe-reroll", buildGraph(1))
	e.waitFor("rerolled fs/output publication", func() bool {
		run := e.readRun(runKey2)
		return run.GetVisits()["pack"].GetCount() == 1 && len(run.GetActivations()) == 0
	})
	html3, _ := e.readUnixFSFile(outputFS, "index.html")
	if !strings.Contains(html3, "gen=1") {
		t.Fatalf("rerolled index.html = %q, want gen=1", html3)
	}
	if summarizeCalls.Load() != 2 || renderCalls.Load() != 3 {
		t.Fatalf("calls after generation re-roll = (%d, %d), want (2, 3) (summary cached, html rerolled)", summarizeCalls.Load(), renderCalls.Load())
	}
}

// TestUnixfsLlmFlowgraphInPlaceKeyedFanout verifies configurable in-place mode
// (unixfs-write-files) and directory-wide **/*.org keyed fan-out with zero
// watch feedback loops.
func TestUnixfsLlmFlowgraphInPlaceKeyedFanout(t *testing.T) {
	// Set up a mock LLM provider counting calls.
	var summarizeCalls, renderCalls atomic.Int32
	completer := flowgraph_llm.CompleterFunc(func(_ context.Context, req *flowgraph_llm.CompleteRequest) (*flowgraph_llm.CompleteResponse, error) {
		switch req.Config.GetPrompt() {
		case "summarize":
			summarizeCalls.Add(1)
			return &flowgraph_llm.CompleteResponse{Output: []byte("SUM:" + string(req.Inputs["doc"])), Spend: 1}, nil
		case "render-html":
			renderCalls.Add(1)
			return &flowgraph_llm.CompleteResponse{Output: []byte("<p>" + string(req.Inputs["summary"]) + "</p>"), Spend: 1}, nil
		default:
			return nil, fmt.Errorf("unexpected prompt %q", req.Config.GetPrompt())
		}
	})
	e := newFlowgraphTestEnv(t, completer)

	// Initialize one shared workspace UnixFS with two .org files in different dirs.
	const workspaceFS = "fs/workspace"
	e.initUnixFS(workspaceFS)
	e.writeUnixFSFiles(workspaceFS, map[string]string{
		"a.org":       "alpha",
		"notes/b.org": "beta",
	})

	// Build a keyed Flowgraph writing {{stem}}.summary.md and {{stem}}.html in place.
	sumTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{
		Prompt: "summarize", Model: "mock", InputNames: []string{"doc"}, OutputPort: "summary",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	htmlTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{
		Prompt: "render-html", Model: "mock", InputNames: []string{"summary"}, OutputPort: "html",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	graph := &s4wave_flowgraph.Flowgraph{
		Name: "In-place keyed fanout",
		Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"src": {
				TypeId:     s4wave_flowgraph.EventSourceNodeTypeID,
				ObjectKey:  workspaceFS,
				Parameters: map[string]string{resource_unixfs.EventSourceGlobParameter: "**/*.org"},
				Ports:      []*s4wave_flowgraph.FlowgraphPort{actPort("event", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
			},
			"extract": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("in", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
					Keyed:  true,
					Target: jsonTarget(space_exec.UnixfsExtractFileConfigID, space_exec.UnixfsExtractFileConfig{Input: "in", Output: "doc"}, "doc", true),
				}},
			},
			"summarize": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Keyed: true, Target: sumTarget}},
			},
			"render": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("html", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Keyed: true, Target: htmlTarget}},
			},
			"write": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("html", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("done", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
					Keyed: true,
					Target: jsonTarget(space_exec.UnixfsWriteFilesConfigID, space_exec.UnixfsWriteFilesConfig{
						ObjectKey: workspaceFS,
						Files: map[string]string{
							"{{stem}}.summary.md": "summary",
							"{{stem}}.html":       "html",
						},
						Output: "done",
					}, "done", false),
				}},
			},
		},
		Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"c1": {OutputNode: "src", OutputPort: "event", InputNode: "extract", InputPort: "in"},
			"c2": {OutputNode: "extract", OutputPort: "doc", InputNode: "summarize", InputPort: "doc"},
			"c3": {OutputNode: "summarize", OutputPort: "summary", InputNode: "render", InputPort: "summary"},
			"c4": {OutputNode: "summarize", OutputPort: "summary", InputNode: "write", InputPort: "summary"},
			"c5": {OutputNode: "render", OutputPort: "html", InputNode: "write", InputPort: "html"},
		},
	}

	// Start the standing graph and verify both documents land with zero feedback loop.
	runKey := e.startStandingGraph("flowgraph/inplace-fanout", graph)
	e.waitFor("both keyed documents written in place", func() bool {
		run := e.readRun(runKey)
		return run.GetVisits()["write"].GetCount() == 2 && len(run.GetActivations()) == 0
	})
	time.Sleep(300 * time.Millisecond)
	if summarizeCalls.Load() != 2 || renderCalls.Load() != 2 {
		t.Fatalf("in-place calls = (%d, %d), want (2, 2) with zero feedback loops", summarizeCalls.Load(), renderCalls.Load())
	}
	if got, ok := e.readUnixFSFile(workspaceFS, "a.html"); !ok || got != "<p>SUM:alpha</p>" {
		t.Fatalf("a.html = (%q, %v), want <p>SUM:alpha</p>", got, ok)
	}
	if got, ok := e.readUnixFSFile(workspaceFS, "notes/b.html"); !ok || got != "<p>SUM:beta</p>" {
		t.Fatalf("notes/b.html = (%q, %v), want <p>SUM:beta</p>", got, ok)
	}
}

// TestLlmTransformMaxSpendPause verifies that exceeding FlowgraphBound.max_spend
// pauses the Step branch cleanly without invoking the LLM provider again.
func TestLlmTransformMaxSpendPause(t *testing.T) {
	// Set up a completer reporting 10 spend units per call.
	var calls atomic.Int32
	completer := flowgraph_llm.CompleterFunc(func(_ context.Context, req *flowgraph_llm.CompleteRequest) (*flowgraph_llm.CompleteResponse, error) {
		calls.Add(1)
		return &flowgraph_llm.CompleteResponse{Output: []byte("ok"), Spend: 10}, nil
	})
	e := newFlowgraphTestEnv(t, completer)

	// Initialize source UnixFS and a graph capped at MaxSpend=10.
	const sourceFS = "fs/spend-src"
	e.initUnixFS(sourceFS)
	e.writeUnixFSFiles(sourceFS, map[string]string{"doc.org": "v1"})
	sumTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{
		Prompt: "summarize", Model: "mock", InputNames: []string{"doc"}, OutputPort: "summary",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	graph := &s4wave_flowgraph.Flowgraph{
		Name: "Spend cap test",
		Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"src": {
				TypeId:     s4wave_flowgraph.EventSourceNodeTypeID,
				ObjectKey:  sourceFS,
				Parameters: map[string]string{resource_unixfs.EventSourcePathParameter: "doc.org"},
				Ports:      []*s4wave_flowgraph.FlowgraphPort{actPort("event", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)},
			},
			"extract": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("in", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
					Target: jsonTarget(space_exec.UnixfsExtractFileConfigID, space_exec.UnixfsExtractFileConfig{Input: "in", FilePath: "doc.org", Output: "doc"}, "doc", false),
				}},
			},
			"summarize": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				Ports: []*s4wave_flowgraph.FlowgraphPort{
					actPort("doc", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
					actPort("summary", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
				},
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
					Target: sumTarget,
					Bound:  &s4wave_flowgraph.FlowgraphBound{MaxSpend: 10},
				}},
			},
		},
		Connections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"c1": {OutputNode: "src", OutputPort: "event", InputNode: "extract", InputPort: "in"},
			"c2": {OutputNode: "extract", OutputPort: "doc", InputNode: "summarize", InputPort: "doc"},
		},
	}

	// First edit consumes the 10-unit spend budget; second edit pauses the branch.
	runKey := e.startStandingGraph("flowgraph/spend-cap", graph)
	e.waitFor("first activation spend recorded", func() bool {
		run := e.readRun(runKey)
		return run.GetVisits()["summarize"].GetSpend() == 10 && len(run.GetActivations()) == 0
	})
	e.writeUnixFSFiles(sourceFS, map[string]string{"doc.org": "v2"})
	e.waitFor("second activation paused on max_spend", func() bool {
		run := e.readRun(runKey)
		return len(run.GetPausedBranches()) == 1 && run.GetPausedBranches()[0].GetNodeId() == "summarize"
	})
	if calls.Load() != 1 {
		t.Fatalf("completer calls = %d, want 1 (paused before second call)", calls.Load())
	}
}
