package space_migration_test

import (
	"context"
	"testing"

	forge_dashboard "github.com/s4wave/spacewave/core/forge/dashboard"
	space_migration "github.com/s4wave/spacewave/core/space/migration"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	world_db "github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_alarm "github.com/s4wave/spacewave/sdk/alarm"
	s4wave_appconnector "github.com/s4wave/spacewave/sdk/appconnector"
	s4wave_canvas "github.com/s4wave/spacewave/sdk/canvas"
	s4wave_canvas_world "github.com/s4wave/spacewave/sdk/canvas/world"
	s4wave_chat "github.com/s4wave/spacewave/sdk/chat"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_kv_world "github.com/s4wave/spacewave/sdk/kv/world"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_paper "github.com/s4wave/spacewave/sdk/paper"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
	s4wave_unixfs_world "github.com/s4wave/spacewave/sdk/unixfs/world"
)

func TestBuiltInHandlersDecodeAndSerializePopulatedWorldPayloads(t *testing.T) {
	// Open a World testbed for built-in payload inspection and rewriting.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Define and store one payload for each built-in ObjectType.
	fixtures := []struct {
		key     string
		typeID  string
		payload block.Block
	}{
		{"settings", space_world.SpaceSettingsTypeID, space_world.NewSpaceSettingsBlock()},
		{"layout", s4wave_layout_world.ObjectLayoutTypeID, s4wave_layout_world.NewObjectLayoutBlock()},
		{"unixfs", s4wave_unixfs_world.UnixFSTypeID, unixfs_block.NewFSNodeBlock()},
		{"git-repo", git_world.GitRepoTypeID, git_block.NewRepo()},
		{"git-worktree", git_world.WorktreeTypeID, git_world.NewWorktreeBlock()},
		{"canvas", s4wave_canvas_world.CanvasTypeID, s4wave_canvas.NewCanvasStorage()},
		{"kv", s4wave_kv_world.KvStoreTypeID, kvtx_block.NewKeyValueStore(0)},
		{"cluster", forge_cluster.ClusterTypeID, forge_cluster.NewClusterBlock()},
		{"job", forge_job.JobTypeID, forge_job.NewJobBlock()},
		{"task", forge_task.TaskTypeID, forge_task.NewTaskBlock()},
		{"pass", forge_pass.PassTypeID, forge_pass.NewPassBlock()},
		{"execution", forge_execution.ExecutionTypeID, forge_execution.NewExecutionBlock()},
		{"worker", forge_worker.WorkerTypeID, forge_worker.NewWorkerBlock()},
		{"dashboard", forge_dashboard.ForgeDashboardTypeID, &forge_dashboard.ForgeDashboard{}},
		{"channel", s4wave_chat.ChatChannelTypeID, s4wave_chat.NewChatChannelBlock()},
		{"message", s4wave_chat.ChatMessageTypeID, s4wave_chat.NewChatMessageBlock()},
		{"device", s4wave_device.DeviceTypeID, s4wave_device.NewDeviceBlock()},
		{"flowgraph", s4wave_flowgraph.FlowgraphTypeID, s4wave_flowgraph.NewFlowgraphBlock()},
		{"flowgraph-run", s4wave_flowgraph.FlowgraphRunTypeID, s4wave_flowgraph.NewFlowgraphRunBlock()},
		{"terminal", s4wave_terminal.TerminalTypeID, s4wave_terminal.NewTerminalBlock()},
		{"ssh-host", s4wave_sshhost.SshHostTypeID, s4wave_sshhost.NewSshHostBlock()},
		{"app-connector", s4wave_appconnector.AppConnectorTypeID, s4wave_appconnector.NewAppConnectorBlock()},
		{"app-snapshot", s4wave_appconnector.AppSnapshotTypeID, s4wave_appconnector.NewAppSnapshotBlock()},
		{"secret", s4wave_secret.SecretTypeID, s4wave_secret.NewSecretBlock()},
		{"alarm", s4wave_alarm.AlarmTypeID, &s4wave_alarm.Alarm{Title: "disk"}},
		{"printer", s4wave_paper.PrinterTypeID, s4wave_paper.NewPrinterBlock()},
		{"scanner", s4wave_paper.ScannerTypeID, s4wave_paper.NewScannerBlock()},
		{"connection", s4wave_paper.ConnectionTypeID, &s4wave_paper.Connection{DeviceObjectKey: "device", MachineObjectKey: "printer"}},
	}
	for _, fixture := range fixtures {
		setObjectBlock(t, ctx, tb.WorldState, fixture.key, fixture.typeID, fixture.payload)
	}

	// Construct the built-in registry and identity mappings.
	registry, err := space_migration.BuiltInRegistry()
	if err != nil {
		t.Fatal(err)
	}
	mapping := space_migration.NewIdentityMap()
	for _, fixture := range fixtures {
		mapping.ObjectKeys[fixture.key] = fixture.key
	}

	// Inspect and rewrite every stored built-in payload.
	for _, fixture := range fixtures {
		// Require the built-in handler for this fixture ObjectType.
		handler := registry.Lookup(fixture.typeID)
		if handler == nil {
			t.Fatalf("handler missing for %s", fixture.typeID)
		}

		// Verify the built-in handler can inspect the fixture payload.
		object := &space_migration.ObjectDescriptor{ObjectKey: fixture.key, ObjectType: fixture.typeID, World: tb.WorldState}
		if _, err := handler.Inspect(ctx, object); err != nil {
			t.Fatalf("Inspect(%s): %v", fixture.typeID, err)
		}

		// Rewrite the fixture payload through its built-in handler.
		result, err := handler.Rewrite(ctx, object, mapping)
		if err != nil {
			t.Fatalf("Rewrite(%s): %v", fixture.typeID, err)
		}

		// Verify the fixture rewrite returns a result.
		if result == nil {
			t.Fatalf("Rewrite(%s) returned no result", fixture.typeID)
		}
	}
}

func TestForgeHandlersOwnPopulatedIdentities(t *testing.T) {
	// Open a World testbed for Forge identity inspection and rewriting.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Define populated Forge fixtures and store their payloads.
	value := func(key, parent string) *forge_value.Value {
		return &forge_value.Value{
			ValueType: forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT,
			WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{
				Key: key, ObjectParent: parent, RootRef: &bucket.ObjectRef{BucketId: "source-store"},
			},
		}
	}
	fixtures := []struct {
		key, typeID string
		payload     block.Block
		before      []space_migration.TypedReference
		after       []space_migration.TypedReference
	}{
		{
			key: "cluster", typeID: forge_cluster.ClusterTypeID,
			payload: &forge_cluster.Cluster{PeerId: "cluster-peer"},
			before:  []space_migration.TypedReference{{Kind: space_migration.ReferenceExternal, Value: "cluster-peer"}},
			after:   []space_migration.TypedReference{{Kind: space_migration.ReferenceExternal, Value: "cluster-peer"}},
		},
		{
			key: "job", typeID: forge_job.JobTypeID,
			payload: &forge_job.Job{Result: &forge_value.Result{Success: true}},
		},
		{
			key: "task", typeID: forge_task.TaskTypeID,
			payload: &forge_task.Task{
				PeerId:   "task-peer",
				ValueSet: &forge_target.ValueSet{Inputs: []*forge_value.Value{value("task-object", "task-parent")}},
			},
			before: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "task-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "task-object"},
				{Kind: space_migration.ReferenceObjectKey, Value: "task-parent"},
				{Kind: space_migration.ReferenceBlockStore, Value: "source-store"},
			},
			after: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "task-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "task-object-destination"},
				{Kind: space_migration.ReferenceObjectKey, Value: "task-parent-destination"},
				{Kind: space_migration.ReferenceBlockStore, Value: "destination-store"},
			},
		},
		{
			key: "pass", typeID: forge_pass.PassTypeID,
			payload: &forge_pass.Pass{
				PeerId: "pass-peer",
				ExecStates: []*forge_pass.ExecState{{
					ObjectKey: "pass-execution", PeerId: "execution-peer",
					ValueSet: &forge_target.ValueSet{Outputs: []*forge_value.Value{value("pass-object", "pass-parent")}},
				}},
			},
			before: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "pass-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-execution"},
				{Kind: space_migration.ReferenceExternal, Value: "execution-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-object"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-parent"},
				{Kind: space_migration.ReferenceBlockStore, Value: "source-store"},
			},
			after: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "pass-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-execution-destination"},
				{Kind: space_migration.ReferenceExternal, Value: "execution-peer"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-object-destination"},
				{Kind: space_migration.ReferenceObjectKey, Value: "pass-parent-destination"},
				{Kind: space_migration.ReferenceBlockStore, Value: "destination-store"},
			},
		},
		{
			key: "execution", typeID: forge_execution.ExecutionTypeID,
			payload: &forge_execution.Execution{
				PeerId:   "execution-owner",
				ValueSet: &forge_target.ValueSet{Inputs: []*forge_value.Value{value("execution-object", "execution-parent")}},
			},
			before: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "execution-owner"},
				{Kind: space_migration.ReferenceObjectKey, Value: "execution-object"},
				{Kind: space_migration.ReferenceObjectKey, Value: "execution-parent"},
				{Kind: space_migration.ReferenceBlockStore, Value: "source-store"},
			},
			after: []space_migration.TypedReference{
				{Kind: space_migration.ReferenceExternal, Value: "execution-owner"},
				{Kind: space_migration.ReferenceObjectKey, Value: "execution-object-destination"},
				{Kind: space_migration.ReferenceObjectKey, Value: "execution-parent-destination"},
				{Kind: space_migration.ReferenceBlockStore, Value: "destination-store"},
			},
		},
		{
			key: "worker", typeID: forge_worker.WorkerTypeID,
			payload: &forge_worker.Worker{Name: "worker-name"},
		},
		{
			key: "dashboard", typeID: forge_dashboard.ForgeDashboardTypeID,
			payload: &forge_dashboard.ForgeDashboard{Name: "dashboard-name"},
		},
		{
			key: "alarm", typeID: s4wave_alarm.AlarmTypeID,
			payload: &s4wave_alarm.Alarm{Title: "disk", AcknowledgedBy: "alarm-peer"},
			before:  []space_migration.TypedReference{{Kind: space_migration.ReferenceExternal, Value: "alarm-peer"}},
			after:   []space_migration.TypedReference{{Kind: space_migration.ReferenceExternal, Value: "alarm-peer"}},
		},
	}
	for _, fixture := range fixtures {
		setObjectBlock(t, ctx, tb.WorldState, fixture.key, fixture.typeID, fixture.payload)
	}

	// Construct the Forge registry and destination identity mappings.
	registry, err := space_migration.BuiltInRegistry()
	if err != nil {
		t.Fatal(err)
	}
	mapping := space_migration.NewIdentityMap()
	mapping.BlockStoreIDs["source-store"] = "destination-store"
	for _, fixture := range fixtures {
		mapping.ObjectKeys[fixture.key] = fixture.key + "-destination"
	}
	for _, key := range []string{"task-object", "task-parent", "pass-execution", "pass-object", "pass-parent", "execution-object", "execution-parent"} {
		mapping.ObjectKeys[key] = key + "-destination"
	}

	// Inspect and rewrite every Forge fixture through its registered handler.
	for _, fixture := range fixtures {
		// Inspect the Forge fixture and require the expected source references.
		handler := registry.Lookup(fixture.typeID)
		object := &space_migration.ObjectDescriptor{ObjectKey: fixture.key, ObjectType: fixture.typeID, World: tb.WorldState}
		inspection, err := handler.Inspect(ctx, object)
		if err != nil {
			t.Fatalf("Inspect(%s): %v", fixture.typeID, err)
		}

		// Verify the Forge inspection preserves all source identities.
		assertForgeReferences(t, fixture.typeID+" inspect", inspection.References, fixture.before)

		// Rewrite the Forge fixture with the destination mappings.
		result, err := handler.Rewrite(ctx, object, mapping)
		if err != nil {
			t.Fatalf("Rewrite(%s): %v", fixture.typeID, err)
		}

		// Verify the Forge rewrite reports the expected destination identities.
		assertForgeReferences(t, fixture.typeID+" rewrite", result.References, fixture.after)
	}
}

func TestFlowgraphHandlerRewritesTargetAndPlacementIdentities(t *testing.T) {
	// Store a Flowgraph whose Step Target reads an object and an object snapshot.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	graph := &s4wave_flowgraph.Flowgraph{
		Name: "graph",
		Nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"room": {TypeId: "chat/channel", ObjectKey: "bound-object"},
			"step": {
				TypeId: s4wave_flowgraph.StepNodeTypeID,
				StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
					Step: &s4wave_flowgraph.FlowgraphStep{
						Prompt: "unchanged",
						Target: &forge_target.Target{
							Inputs: []*forge_target.Input{
								{
									Name:        "object",
									InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
									WorldObject: &forge_target.InputWorldObject{ObjectKey: "input-object"},
								},
								{
									Name:      "snapshot",
									InputType: forge_target.InputType_InputType_VALUE,
									Value: &forge_value.Value{
										ValueType: forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT,
										WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{
											Key: "snapshot-object", RootRef: &bucket.ObjectRef{BucketId: "source-store"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	setObjectBlock(t, ctx, tb.WorldState, "graph", s4wave_flowgraph.FlowgraphTypeID, graph)

	// Describe the graph with placement edges on a Device and an actor.
	object := &space_migration.ObjectDescriptor{
		ObjectKey:  "graph",
		ObjectType: s4wave_flowgraph.FlowgraphTypeID,
		World:      tb.WorldState,
		GraphReferences: []string{
			"<graph>", s4wave_flowgraph.DevicePlacementPredicate, "<device>", `"tcp"`,
			"<graph>", s4wave_flowgraph.ActorPlacementPredicate, "<actor>", `"step"`,
		},
	}
	registry, err := space_migration.BuiltInRegistry()
	if err != nil {
		t.Fatal(err)
	}
	handler := registry.Lookup(s4wave_flowgraph.FlowgraphTypeID)

	// Verify the inspection reports the Target and placement identities.
	inspection, err := handler.Inspect(ctx, object)
	if err != nil {
		t.Fatalf("Inspect(flowgraph): %v", err)
	}
	var objectKeys []space_migration.TypedReference
	for _, reference := range inspection.References {
		if reference.Kind != space_migration.ReferenceGraphIRI {
			objectKeys = append(objectKeys, reference)
		}
	}
	assertForgeReferences(t, "flowgraph inspect", objectKeys, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "bound-object"},
		{Kind: space_migration.ReferenceObjectKey, Value: "input-object"},
		{Kind: space_migration.ReferenceObjectKey, Value: "snapshot-object"},
		{Kind: space_migration.ReferenceBlockStore, Value: "source-store"},
		{Kind: space_migration.ReferenceObjectKey, Value: "device"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actor"},
	})

	// Rewrite the graph with destination identities.
	mapping := space_migration.NewIdentityMap()
	mapping.BlockStoreIDs["source-store"] = "destination-store"
	for _, key := range []string{"bound-object", "input-object", "snapshot-object", "device", "actor"} {
		mapping.ObjectKeys[key] = key + "-destination"
	}
	result, err := handler.Rewrite(ctx, object, mapping)
	if err != nil {
		t.Fatalf("Rewrite(flowgraph): %v", err)
	}

	// Verify the rewrite reports the destination identities.
	assertForgeReferences(t, "flowgraph rewrite", result.References, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "bound-object-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "input-object-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "snapshot-object-destination"},
		{Kind: space_migration.ReferenceBlockStore, Value: "destination-store"},
		{Kind: space_migration.ReferenceObjectKey, Value: "device-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actor-destination"},
	})

	// Verify the payload carries the destination identities and keeps the other
	// fields.
	var rewritten s4wave_flowgraph.Flowgraph
	if err := rewritten.UnmarshalVT(result.Payload); err != nil {
		t.Fatal(err)
	}
	step := rewritten.GetNodes()["step"].GetStep()
	inputs := step.GetTarget().GetInputs()
	if got := inputs[0].GetWorldObject().GetObjectKey(); got != "input-object-destination" {
		t.Fatalf("rewritten input object key = %q", got)
	}
	snapshot := inputs[1].GetValue().GetWorldObjectSnapshot()
	if snapshot.GetKey() != "snapshot-object-destination" || snapshot.GetRootRef().GetBucketId() != "destination-store" {
		t.Fatalf("rewritten snapshot = %v", snapshot)
	}
	if got := rewritten.GetNodes()["room"].GetObjectKey(); got != "bound-object-destination" {
		t.Fatalf("rewritten node object key = %q", got)
	}
	if rewritten.GetName() != "graph" || step.GetPrompt() != "unchanged" {
		t.Fatalf("rewrite changed unreferenced fields: %v", &rewritten)
	}
}

// taskArrival builds an arrival of a Task output.
func taskArrival(nodeID, port, taskKey, outputName string) *s4wave_flowgraph.FlowgraphArrival {
	return &s4wave_flowgraph.FlowgraphArrival{
		NodeId: nodeID,
		Port:   port,
		Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
			TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: taskKey, OutputName: outputName},
		},
	}
}

// eventArrival builds an arrival of an event on a World object.
func eventArrival(nodeID, port, objectKey, eventID string) *s4wave_flowgraph.FlowgraphArrival {
	return &s4wave_flowgraph.FlowgraphArrival{
		NodeId: nodeID,
		Port:   port,
		Source: &s4wave_flowgraph.FlowgraphArrival_Event{
			Event: &s4wave_flowgraph.FlowgraphEvent{ObjectKey: objectKey, EventId: eventID},
		},
	}
}

func TestFlowgraphRunHandlerRewritesFlowgraphJobAndTaskKeys(t *testing.T) {
	// Start the World testbed.
	ctx := context.Background()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Store a run that references its Flowgraph, Job, Cluster, parent callback,
	// Tasks, actors, child runs, paused gates, and placement destinations.
	run := &s4wave_flowgraph.FlowgraphRun{
		FlowgraphKey:      "graph",
		FlowgraphRevision: 7,
		JobKey:            "run/job",
		ClusterKey:        "forge/cluster/main",
		ParentCallback: &s4wave_flowgraph.FlowgraphParentCallback{
			ParentRunKey:  "parent-run",
			ParentTaskKey: "parent-run/job/task-0",
			ParentNodeId:  "call-child",
			ParentPort:    "done",
		},
		State:       s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
		PausedNode:  "step",
		PauseReason: "unchanged",
		PausedBranches: []*s4wave_flowgraph.FlowgraphPausedBranch{{
			NodeId:        "step",
			Reason:        "gate closed",
			GateObjectKey: "gate/deploy",
		}},
		Placements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
			"step": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
				Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
				ObjectKey: "devices/laptop",
			}}},
		},
		Activations: []*s4wave_flowgraph.FlowgraphActivation{{
			NodeId:   "step",
			TaskKey:  "run/job/task-1",
			ActorKey: "actors/step-1",
			Inputs:   []*s4wave_flowgraph.FlowgraphArrival{taskArrival("step", "in", "run/job/task-0", "out")},
			Key:      "k",
			Inbox: []*s4wave_flowgraph.FlowgraphLiveInput{
				{Seq: 1, Arrival: eventArrival("step", "in", "events/live", "event-0")},
			},
			LastInputSeq: 1,
		}, {
			NodeId:      "sub",
			ChildRunKey: "run/child-1",
		}},
		Arrivals: []*s4wave_flowgraph.FlowgraphArrival{
			taskArrival("next", "in", "run/job/task-1", "out"),
			eventArrival("next", "events", "events/room", "event-1"),
			{NodeId: "step"},
		},
		Visits: map[string]*s4wave_flowgraph.FlowgraphVisits{"step": {Count: 1, Spend: 3}},
		Settled: map[string]*s4wave_flowgraph.FlowgraphActivation{
			"last": {NodeId: "last", TaskKey: "run/job/task-2", ActorKey: "actors/last-1", Done: true},
			"sub":  {NodeId: "sub", ChildRunKey: "run/child-0", Done: true},
		},
	}
	setObjectBlock(t, ctx, tb.WorldState, "run", s4wave_flowgraph.FlowgraphRunTypeID, run)

	// Look up the built-in Flowgraph run handler.
	object := &space_migration.ObjectDescriptor{ObjectKey: "run", ObjectType: s4wave_flowgraph.FlowgraphRunTypeID, World: tb.WorldState}
	registry, err := space_migration.BuiltInRegistry()
	if err != nil {
		t.Fatal(err)
	}
	handler := registry.Lookup(s4wave_flowgraph.FlowgraphRunTypeID)

	// Verify the inspection reports each distinct key once.
	inspection, err := handler.Inspect(ctx, object)
	if err != nil {
		t.Fatalf("Inspect(flowgraph run): %v", err)
	}
	assertForgeReferences(t, "flowgraph run inspect", inspection.References, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "graph"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job"},
		{Kind: space_migration.ReferenceObjectKey, Value: "parent-run"},
		{Kind: space_migration.ReferenceObjectKey, Value: "parent-run/job/task-0"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-1"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actors/step-1"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-0"},
		{Kind: space_migration.ReferenceObjectKey, Value: "events/live"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/child-1"},
		{Kind: space_migration.ReferenceObjectKey, Value: "events/room"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-2"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actors/last-1"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/child-0"},
		{Kind: space_migration.ReferenceObjectKey, Value: "gate/deploy"},
		{Kind: space_migration.ReferenceObjectKey, Value: "devices/laptop"},
	})

	// Verify cluster_key is excluded from inspection.Dependencies so partial
	// moves do not pull an unrelated Cluster into the closure.
	wantDeps := []string{
		"graph",
		"run/job",
		"parent-run",
		"parent-run/job/task-0",
		"run/job/task-1",
		"actors/step-1",
		"run/job/task-0",
		"events/live",
		"run/child-1",
		"events/room",
		"run/job/task-2",
		"actors/last-1",
		"run/child-0",
		"gate/deploy",
		"devices/laptop",
	}
	depSet := make(map[string]struct{}, len(inspection.Dependencies))
	for _, dep := range inspection.Dependencies {
		depSet[dep] = struct{}{}
	}
	if _, pulled := depSet["forge/cluster/main"]; pulled {
		t.Fatalf("inspection.Dependencies unexpectedly includes cluster_key: %v", inspection.Dependencies)
	}
	for _, dep := range wantDeps {
		if _, ok := depSet[dep]; !ok {
			t.Fatalf("inspection.Dependencies missing %q: %v", dep, inspection.Dependencies)
		}
	}

	// Rewrite the run with destination keys, including the optional Cluster.
	mapping := space_migration.NewIdentityMap()
	for _, reference := range inspection.References {
		key := reference.Value
		mapping.ObjectKeys[key] = key + "-destination"
	}
	mapping.ObjectKeys["forge/cluster/main"] = "forge/cluster/main-destination"
	result, err := handler.Rewrite(ctx, object, mapping)
	if err != nil {
		t.Fatalf("Rewrite(flowgraph run): %v", err)
	}
	assertForgeReferences(t, "flowgraph run rewrite", result.References, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "graph-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "parent-run-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "parent-run/job/task-0-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-1-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actors/step-1-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-0-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "events/live-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/child-1-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "events/room-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/job/task-2-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "actors/last-1-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "run/child-0-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "gate/deploy-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "devices/laptop-destination"},
	})

	// Decode the rewritten payload.
	var rewritten s4wave_flowgraph.FlowgraphRun
	if err := rewritten.UnmarshalVT(result.Payload); err != nil {
		t.Fatal(err)
	}

	// Verify the payload carries the destination keys and keeps the other
	// fields.
	want := run.CloneVT()
	want.FlowgraphKey = "graph-destination"
	want.JobKey = "run/job-destination"
	want.ClusterKey = "forge/cluster/main-destination"
	want.ParentCallback.ParentRunKey = "parent-run-destination"
	want.ParentCallback.ParentTaskKey = "parent-run/job/task-0-destination"
	want.PausedBranches[0].GateObjectKey = "gate/deploy-destination"
	want.Placements["step"].Copies[0].ObjectKey = "devices/laptop-destination"
	want.Activations[0].TaskKey = "run/job/task-1-destination"
	want.Activations[0].ActorKey = "actors/step-1-destination"
	want.Activations[0].Inputs[0].GetTaskOutput().TaskKey = "run/job/task-0-destination"
	want.Activations[0].Inbox[0].GetArrival().GetEvent().ObjectKey = "events/live-destination"
	want.Activations[1].ChildRunKey = "run/child-1-destination"
	want.Settled["last"].TaskKey = "run/job/task-2-destination"
	want.Settled["last"].ActorKey = "actors/last-1-destination"
	want.Settled["sub"].ChildRunKey = "run/child-0-destination"
	want.Arrivals[0].GetTaskOutput().TaskKey = "run/job/task-1-destination"
	want.Arrivals[1].GetEvent().ObjectKey = "events/room-destination"
	if !rewritten.EqualVT(want) {
		t.Fatalf("rewritten run = %v, want %v", &rewritten, want)
	}

	// Verify a partial move without the Cluster clears cluster_key instead of
	// failing or leaving a stale key pointing at the source Space.
	delete(mapping.ObjectKeys, "forge/cluster/main")
	partial, err := handler.Rewrite(ctx, object, mapping)
	if err != nil {
		t.Fatalf("Rewrite(partial flowgraph run): %v", err)
	}
	var partialRun s4wave_flowgraph.FlowgraphRun
	if err := partialRun.UnmarshalVT(partial.Payload); err != nil {
		t.Fatal(err)
	}
	want.ClusterKey = ""
	if !partialRun.EqualVT(want) {
		t.Fatalf("partial rewritten run = %v, want %v", &partialRun, want)
	}
	for _, ref := range partial.References {
		if ref.Value == "forge/cluster/main" || ref.Value == "forge/cluster/main-destination" {
			t.Fatalf("partial rewrite unexpectedly retained cluster ref %+v", ref)
		}
	}
}

func TestGitWorktreeLinksAreOwnedThroughRegistryAndPlanner(t *testing.T) {
	// Open source and destination Worlds for Git worktree migration.
	ctx := context.Background()
	source, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Release()
	destination, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Release()

	// Populate Git repository, worktree, and workdir objects with graph links.
	setObjectBlock(t, ctx, source.WorldState, "repo", git_world.GitRepoTypeID, git_block.NewRepo())
	setObjectBlock(t, ctx, source.WorldState, "worktree", git_world.WorktreeTypeID, &git_world.Worktree{
		HeadRefStore: &git_world.HeadRefStore{SubmoduleName: "main"},
	})
	setObjectBlock(t, ctx, source.WorldState, "workdir", s4wave_unixfs_world.UnixFSTypeID, &unixfs_block.FSNode{
		NodeType: unixfs_block.NodeType_NodeType_FILE,
	})
	for _, quad := range []world_db.GraphQuad{
		world_db.NewGraphQuadWithKeys("worktree", git_world.GitRepoPred, "repo", ""),
		world_db.NewGraphQuadWithKeys("worktree", git_world.GitWorktreeWorkdirPred, "workdir", ""),
	} {
		if err := source.WorldState.SetGraphQuad(ctx, quad); err != nil {
			t.Fatal(err)
		}
	}

	// Construct the registry and Git worktree descriptor for inspection.
	registry, err := space_migration.BuiltInRegistry()
	if err != nil {
		t.Fatal(err)
	}
	worktree := &space_migration.ObjectDescriptor{
		ObjectKey:  "worktree",
		ObjectType: git_world.WorktreeTypeID,
		World:      source.WorldState,
		GraphReferences: []string{
			"<worktree>", git_world.GitRepoPred, "<repo>", "",
			"<worktree>", git_world.GitWorktreeWorkdirPred, "<workdir>", "",
		},
	}

	// Inspect the Git worktree through its registered handler.
	inspection, err := registry.Inspect(ctx, worktree)
	if err != nil {
		t.Fatalf("Registry.Inspect(worktree): %v", err)
	}

	// Verify the Git worktree inspection owns repository and workdir links.
	assertForgeReferences(t, "worktree inspect", inspection.References, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "repo"},
		{Kind: space_migration.ReferenceObjectKey, Value: "workdir"},
		{Kind: space_migration.ReferenceGraphIRI, Value: "<worktree>"},
		{Kind: space_migration.ReferenceGraphIRI, Value: git_world.GitRepoPred},
		{Kind: space_migration.ReferenceGraphIRI, Value: "<repo>"},
		{Kind: space_migration.ReferenceGraphIRI, Value: "<worktree>"},
		{Kind: space_migration.ReferenceGraphIRI, Value: git_world.GitWorktreeWorkdirPred},
		{Kind: space_migration.ReferenceGraphIRI, Value: "<workdir>"},
	})

	// Rewrite the Git worktree using destination object keys.
	mapping := space_migration.NewIdentityMap()
	mapping.ObjectKeys["repo"] = "repo-destination"
	mapping.ObjectKeys["workdir"] = "workdir-destination"
	rewrite, err := registry.Lookup(git_world.WorktreeTypeID).Rewrite(ctx, worktree, mapping)
	if err != nil {
		t.Fatalf("Registry.Rewrite(worktree): %v", err)
	}

	// Verify the Git worktree rewrite reports mapped object references.
	assertForgeReferences(t, "worktree rewrite", rewrite.References, []space_migration.TypedReference{
		{Kind: space_migration.ReferenceObjectKey, Value: "repo-destination"},
		{Kind: space_migration.ReferenceObjectKey, Value: "workdir-destination"},
	})

	// Plan migration of the Git worktree and its dependency closure.
	preview, err := space_migration.NewPlanner(registry).Plan(ctx, &space_migration.PlannerInput{
		SourceSpaceID:      "source-space",
		DestinationSpaceID: "destination-space",
		Source:             source.WorldState,
		Destination:        destination.WorldState,
		SelectedObjectKeys: []string{"worktree"},
	})
	if err != nil {
		t.Fatalf("Planner.Plan(worktree): %v", err)
	}

	// Verify the planned Git closure contains all three objects and no blockers.
	if preview.GetProgress().GetObjectsPlanned() != 3 {
		t.Fatalf("planned closure = %d, want repo/worktree/workdir", preview.GetProgress().GetObjectsPlanned())
	}
	if len(preview.GetBlockers()) != 0 {
		t.Fatalf("planner blockers = %#v", preview.GetBlockers())
	}
}

func assertForgeReferences(t *testing.T, label string, got, want []space_migration.TypedReference) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s references = %#v, want %#v", label, got, want)
	}
	for index := range want {
		if got[index].Kind != want[index].Kind || got[index].Value != want[index].Value {
			t.Fatalf("%s references = %#v, want %#v", label, got, want)
		}
	}
}
