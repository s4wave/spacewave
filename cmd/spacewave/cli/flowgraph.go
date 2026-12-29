//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_target "github.com/s4wave/spacewave/forge/target"
	os_system "github.com/s4wave/spacewave/os/system"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// flowgraphArgs selects the daemon, Space, and Flowgraph for a subcommand.
type flowgraphArgs struct {
	key        string
	statePath  string
	spaceID    string
	sessionIdx int
	output     string

	// expectRevision is the revision an edit was read from, or zero to accept any.
	expectRevision uint64
}

// BuildFlags returns the flags shared by every flowgraph subcommand.
func (a *flowgraphArgs) BuildFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:        "flowgraph",
			Aliases:     []string{"f"},
			Usage:       "Flowgraph object key (default: the only Flowgraph in the Space)",
			EnvVars:     []string{"SPACEWAVE_FLOWGRAPH"},
			Destination: &a.key,
		},
		statePathFlag(&a.statePath),
		socketPathFlag(),
		&cli.StringFlag{
			Name:        "space",
			Usage:       "Space ID or name (default: the only Space)",
			EnvVars:     []string{"SPACEWAVE_SPACE"},
			Destination: &a.spaceID,
		},
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: &a.sessionIdx,
		},
		&cli.StringFlag{
			Name:        "output",
			Aliases:     []string{"o"},
			Usage:       "output format (text/json/yaml)",
			EnvVars:     []string{"SPACEWAVE_OUTPUT"},
			Value:       "text",
			Destination: &a.output,
		},
	}
}

// mountEngine mounts the World engine of the selected Space.
func (a *flowgraphArgs) mountEngine(c *cli.Context) (*sdk_engine.SDKEngine, func(), error) {
	sessionIdx, err := sessionIndexFromInt(a.sessionIdx)
	if err != nil {
		return nil, nil, err
	}
	engine, cleanup, _, err := mountSpaceWorldEngine(c.Context, c, a.statePath, uint(sessionIdx), a.spaceID)
	return engine, cleanup, err
}

// mountResource mounts the typed Resource of the selected Flowgraph, or of the
// Space's only Flowgraph.
func (a *flowgraphArgs) mountResource(c *cli.Context) (flowgraph.SRPCFlowgraphResourceServiceClient, string, func(), error) {
	return a.mountResourceOr(c, discoverFlowgraphObject)
}

// mountResourceOr mounts the typed Resource of the selected Flowgraph, or of the
// one find names when no key was given.
func (a *flowgraphArgs) mountResourceOr(
	c *cli.Context,
	find func(context.Context, *sdk_engine.SDKEngine) (string, error),
) (flowgraph.SRPCFlowgraphResourceServiceClient, string, func(), error) {
	// Resolve the session, then find the Flowgraph when no key was given.
	sessionIdx, err := sessionIndexFromInt(a.sessionIdx)
	if err != nil {
		return nil, "", nil, err
	}
	var discover func(context.Context, *sdk_engine.SDKEngine) (string, error)
	if a.key == "" {
		discover = find
	}

	// Mount the chain from the daemon to the typed object.
	uri := fsURI{sessionIdx: sessionIdx, spaceID: a.spaceID, objectKey: a.key}
	mount, err := mountObjectChain(c, a.statePath, uri, discover)
	if err != nil {
		return nil, "", nil, err
	}
	svc := flowgraph.NewSRPCFlowgraphResourceServiceClient(mount.TypedClient)
	return svc, mount.ObjectKey, mount.release, nil
}

// expectRevisionFlag returns the flag that makes an edit refuse a graph another
// client changed first.
func (a *flowgraphArgs) expectRevisionFlag() cli.Flag {
	return &cli.Uint64Flag{
		Name:        "expect-revision",
		Usage:       "refuse the edit unless the Flowgraph is still at this revision (zero accepts any)",
		Destination: &a.expectRevision,
	}
}

// update applies one edit and prints the resulting snapshot. An edit refused as
// stale prints the current graph and the current body of each node it names, and
// returns an error.
func (a *flowgraphArgs) update(c *cli.Context, req *flowgraph.UpdateFlowgraphRequest) error {
	// Apply the edit through the Flowgraph Resource in one transaction.
	svc, key, cleanup, err := a.mountResource(c)
	if err != nil {
		return err
	}
	defer cleanup()
	req.ExpectedRevision = a.expectRevision
	resp, err := svc.UpdateFlowgraph(c.Context, req)
	if err != nil {
		return errors.Wrap(err, "update flowgraph")
	}
	if err := a.writeSnapshot(key, resp.GetSnapshot()); err != nil || !resp.GetStale() {
		return err
	}

	// Show the settings the summary leaves out, then fail the command.
	if a.output != "json" && a.output != "yaml" {
		if err := writeEditedNodes(os.Stdout, req, resp.GetSnapshot().GetState()); err != nil {
			return err
		}
	}
	stale := &flowgraph.StaleRevisionError{Expected: a.expectRevision, Current: resp.GetSnapshot()}
	return errors.Wrap(stale, "edit refused, showing the current flowgraph")
}

// writeEditedNodes prints the current body of each node the request edits, as
// JSON, so the person whose edit was refused sees what changed.
func writeEditedNodes(w io.Writer, req *flowgraph.UpdateFlowgraphRequest, state *flowgraph.Flowgraph) error {
	// Collect the nodes the request sets, places or removes.
	ids := slices.Collect(maps.Keys(req.GetSetNodes()))
	ids = slices.AppendSeq(ids, maps.Keys(req.GetSetPlacements()))
	ids = append(ids, req.GetRemoveNodeIds()...)
	slices.Sort(ids)

	// Print each one once, or say that it is gone.
	for _, id := range slices.Compact(ids) {
		body := "removed"
		if node, found := state.GetNodes()[id]; found {
			data, err := node.MarshalJSON()
			if err != nil {
				return errors.Wrap(err, "marshal node")
			}
			body = string(data)
		}
		if _, err := io.WriteString(w, "\nCurrent node "+id+": "+body+"\n"); err != nil {
			return err
		}
	}
	return nil
}

// writeSnapshot prints a snapshot as a summary or a document.
func (a *flowgraphArgs) writeSnapshot(key string, snapshot *flowgraph.FlowgraphSnapshot) error {
	// Print documents in the requested format.
	if a.output == "json" || a.output == "yaml" {
		data, err := snapshot.MarshalJSON()
		if err != nil {
			return errors.Wrap(err, "marshal flowgraph")
		}
		return formatOutput(data, a.output)
	}

	// Print the header fields.
	w := os.Stdout
	state := snapshot.GetState()
	writeFields(w, [][2]string{
		{"Flowgraph", key},
		{"Name", state.GetName()},
		{"Revision", strconv.FormatUint(snapshot.GetRevision(), 10)},
	})

	// Print the nodes with their ports and placements.
	if nodes := state.GetNodes(); len(nodes) != 0 {
		io.WriteString(w, "\nNODES:\n")
		rows := [][]string{{"ID", "TYPE", "PORTS", "PLACEMENT"}}
		for _, id := range slices.Sorted(maps.Keys(nodes)) {
			placement := snapshot.GetPlacements()[id]
			rows = append(rows, []string{id, nodes[id].GetTypeId(), describePorts(nodes[id].GetPorts()), describePlacements(placement)})
		}
		writeTable(w, "  ", rows)
	}

	// Print the bound objects with their derived state and declared ports.
	if bindings := snapshot.GetBindings(); len(bindings) != 0 {
		io.WriteString(w, "\nBINDINGS:\n")
		rows := [][]string{{"NODE", "OBJECT", "TYPE", "STATE", "PORTS", "DETAIL"}}
		for _, id := range slices.Sorted(maps.Keys(bindings)) {
			binding := bindings[id]
			rows = append(rows, []string{
				id, binding.GetObjectKey(), binding.GetTypeId(), describeBindingState(binding),
				describePorts(binding.GetPorts()), binding.GetDetail(),
			})
		}
		writeTable(w, "  ", rows)
	}

	// Print the nodes that cannot run here with the reason.
	if drafts := snapshot.GetDrafts(); len(drafts) != 0 {
		io.WriteString(w, "\nDRAFTS (cannot run here):\n")
		rows := [][]string{{"NODE", "REASON"}}
		for _, id := range slices.Sorted(maps.Keys(drafts)) {
			rows = append(rows, []string{id, drafts[id]})
		}
		writeTable(w, "  ", rows)
	}

	// Print what each Device reports, and what a waiting node still needs.
	if statuses := snapshot.GetPlacementStatuses(); len(statuses) != 0 {
		io.WriteString(w, "\nPLACEMENT STATUS:\n")
		rows := [][]string{{"NODE", "DEVICE", "STATE", "DETAIL"}}
		for _, id := range slices.Sorted(maps.Keys(statuses)) {
			for _, placed := range statuses[id].GetCopies() {
				rows = append(rows, []string{id, placed.GetDeviceKey(), describeCapabilityState(placed.GetState()), placed.GetDetail()})
			}
			if waiting := statuses[id].GetWaiting(); waiting != "" {
				rows = append(rows, []string{id, "-", "waiting", waiting})
			}
		}
		writeTable(w, "  ", rows)
	}

	// Print the connections from output to input.
	if connections := state.GetConnections(); len(connections) != 0 {
		io.WriteString(w, "\nCONNECTIONS:\n")
		rows := [][]string{{"ID", "FROM", "TO"}}
		for _, id := range slices.Sorted(maps.Keys(connections)) {
			conn := connections[id]
			from := conn.GetOutputNode() + "." + conn.GetOutputPort()
			to := conn.GetInputNode() + "." + conn.GetInputPort()
			rows = append(rows, []string{id, from, to})
		}
		writeTable(w, "  ", rows)
	}
	return nil
}

// discoverFlowgraphObject finds exactly one Flowgraph in the Space.
func discoverFlowgraphObject(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
	// List the Flowgraphs from one read transaction and require exactly one.
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return "", errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	keys, err := world_types.ListObjectsWithType(ctx, tx, flowgraph.FlowgraphTypeID)
	if err != nil {
		return "", errors.Wrap(err, "list flowgraphs")
	}
	if len(keys) != 1 {
		return "", errors.Errorf("found %d flowgraphs; specify --flowgraph", len(keys))
	}
	return keys[0], nil
}

// newFlowgraphCommand builds the top-level flowgraph command group.
func newFlowgraphCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	return &cli.Command{
		Name:    "flowgraph",
		Aliases: []string{"flowgraphs"},
		Usage:   "author Flowgraphs of Device nodes and Steps",
		Subcommands: []*cli.Command{
			buildFlowgraphCreateCommand(),
			buildFlowgraphShowCommand(),
			buildFlowgraphNodeCommand(),
			buildFlowgraphConnectCommand(),
			buildFlowgraphDisconnectCommand(),
			buildFlowgraphHistoryCommand(),
			buildFlowgraphRestoreCommand(),
			buildFlowgraphUsesCommand(),
			buildFlowgraphTraceCommand(),
			buildFlowgraphHelpCommand(),
			buildFlowgraphRunCommand(),
			buildFlowgraphSplatCommand(),
			buildFlowgraphDevImageCommand(),
		},
	}
}

// flowgraphCreateArgs creates an independently addressed Flowgraph.
type flowgraphCreateArgs struct {
	flowgraphArgs
	name string
	// preset is the ID of the preset the graph starts from, or empty.
	preset string
}

// BuildFlags returns the create flags.
func (a *flowgraphCreateArgs) BuildFlags() []cli.Flag {
	return append(a.flowgraphArgs.BuildFlags(), &cli.StringFlag{
		Name:        "name",
		Usage:       "display name",
		Destination: &a.name,
	}, &cli.StringFlag{
		Name:        "preset",
		Usage:       "start from a preset: latest-file keeps the newest changed file of a Drive",
		Destination: &a.preset,
	})
}

// Run creates the Flowgraph identified by the key argument.
func (a *flowgraphCreateArgs) Run(c *cli.Context) error {
	// Accept a full object key or a bare ID.
	if c.NArg() != 1 {
		return errors.New("create requires <id-or-object-key>")
	}
	key := c.Args().First()
	if _, err := flowgraph.ParseFlowgraphObjectKey(key); err != nil {
		key, err = flowgraph.FlowgraphObjectKey(key)
		if err != nil {
			return err
		}
	}

	// Find the preset before writing anything.
	var edit *flowgraph.UpdateFlowgraphRequest
	if a.preset != "" {
		presets := flowgraph.FlowgraphPresets(key)
		idx := slices.IndexFunc(presets, func(p *flowgraph.FlowgraphPreset) bool { return p.GetId() == a.preset })
		if idx < 0 {
			return errors.Errorf("unknown preset %q", a.preset)
		}
		edit = presets[idx].GetEdit()
	}

	// Create the graph and apply the preset in one World transaction.
	engine, cleanup, err := a.mountEngine(c)
	if err != nil {
		return err
	}
	defer cleanup()
	err = world.ExecTransaction(c.Context, engine, true, func(ctx context.Context, tx world.WorldState) error {
		if _, _, err := tx.ApplyWorldOp(ctx, &flowgraph.CreateFlowgraphOp{ObjectKey: key, Name: a.name}, ""); err != nil || edit == nil {
			return err
		}
		_, err := flowgraph.UpdateFlowgraph(ctx, tx, key, edit)
		return err
	})
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, key+"\n")
	return err
}

// buildFlowgraphUsesCommand builds the uses subcommand.
func buildFlowgraphUsesCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:      "uses",
		Usage:     "list the Flowgraph nodes that use an object or run on it, such as a Drive or a Device",
		ArgsUsage: "<object-key>",
		Flags:     args.BuildFlags(),
		Action: func(c *cli.Context) error {
			// Read the uses in one snapshot.
			if c.NArg() != 1 {
				return errors.New("uses requires <object-key>")
			}
			engine, cleanup, err := args.mountEngine(c)
			if err != nil {
				return err
			}
			defer cleanup()
			var uses []flowgraph.ObjectUse
			err = world.ExecTransaction(c.Context, engine, false, func(ctx context.Context, tx world.WorldState) error {
				var err error
				uses, err = flowgraph.ReadObjectUses(ctx, tx, c.Args().First())
				return err
			})
			if err != nil {
				return err
			}

			// Print one node per line.
			for _, use := range uses {
				how := "bound"
				if use.Placed {
					how = "runs here"
				}
				if _, err := io.WriteString(os.Stdout, use.FlowgraphKey+"\t"+use.NodeID+"\t"+how+"\n"); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// buildFlowgraphCreateCommand builds the create subcommand.
func buildFlowgraphCreateCommand() *cli.Command {
	args := &flowgraphCreateArgs{}
	return &cli.Command{
		Name:      "create",
		Usage:     "create a Flowgraph",
		ArgsUsage: "<id-or-object-key>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// buildFlowgraphShowCommand builds the show subcommand.
func buildFlowgraphShowCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:  "show",
		Usage: "show a Flowgraph's nodes, bound objects, placements, and connections",
		Flags: args.BuildFlags(),
		Action: func(c *cli.Context) error {
			// Read the snapshot through the Flowgraph Resource.
			svc, key, cleanup, err := args.mountResource(c)
			if err != nil {
				return err
			}
			defer cleanup()
			resp, err := svc.GetFlowgraph(c.Context, &flowgraph.GetFlowgraphRequest{})
			if err != nil {
				return errors.Wrap(err, "get flowgraph")
			}
			return args.writeSnapshot(key, resp.GetSnapshot())
		},
	}
}

// buildFlowgraphNodeCommand builds the node command group.
func buildFlowgraphNodeCommand() *cli.Command {
	setArgs := &flowgraphNodeSetArgs{}
	rmArgs := &flowgraphArgs{}
	placeArgs := &flowgraphNodeSetArgs{}
	return &cli.Command{
		Name:  "node",
		Usage: "edit Flowgraph nodes",
		Subcommands: []*cli.Command{
			{
				Name:      "set",
				Usage:     "add or replace a node and its placement",
				ArgsUsage: "<node-id>",
				Flags:     setArgs.BuildFlags(),
				Action:    setArgs.Run,
			},
			{
				Name:      "place",
				Usage:     "place an existing node on a Device, actor or actor template",
				ArgsUsage: "<node-id>",
				Flags:     placeArgs.placementFlags(),
				Action:    placeArgs.place,
			},
			{
				Name:      "rm",
				Usage:     "remove nodes with their placements and connections",
				ArgsUsage: "<node-id>...",
				Flags:     append(rmArgs.BuildFlags(), rmArgs.expectRevisionFlag()),
				Action: func(c *cli.Context) error {
					if c.NArg() == 0 {
						return errors.New("rm requires at least one <node-id>")
					}
					return rmArgs.update(c, &flowgraph.UpdateFlowgraphRequest{RemoveNodeIds: c.Args().Slice()})
				},
			},
		},
	}
}

// flowgraphNodeSetArgs replaces one node and optionally its placement.
type flowgraphNodeSetArgs struct {
	flowgraphArgs
	typeID string
	// params keeps each --param key=value flag verbatim without splitting on commas.
	params  rawStringSlice
	inputs  cli.StringSlice
	outputs cli.StringSlice
	prompt  string
	skills  cli.StringSlice
	device  string
	actor   string
	// template is the object that starts one actor per activation.
	template string
	// object is the Space object the node binds.
	object string
	// targetFile holds a Target in generated protobuf JSON format.
	targetFile string
	// maxVisits bounds this Step's activations.
	maxVisits uint
	// maxSpend bounds this Step's reported spend.
	maxSpend uint64
	// effects marks the Step's side-effect kinds (model, spend, external).
	effects cli.StringSlice
	// effectSummary briefly describes what an effectful Step does externally.
	effectSummary string
	// captureSource identifies the source for a capture Step.
	captureSource string
	// captureSummary briefly describes what a capture Step collects.
	captureSummary string
	// keyed makes the Step hold one running activation per arrival key.
	keyed bool
	// reads makes the node's binding a read that holds nothing.
	reads bool
	// subgraph is the Flowgraph the Step runs as one Step.
	subgraph string
	// needLabels keeps each --need-label key=value verbatim, like params.
	needLabels rawStringSlice
	// needMilliCPU is the CPU a Device must reserve for the node.
	needMilliCPU uint64
	// needMemory is the memory in bytes a Device must reserve for the node.
	needMemory uint64
	// replicas is the number of Devices that each take a copy.
	replicas uint
}

// BuildFlags returns the node set flags.
func (a *flowgraphNodeSetArgs) BuildFlags() []cli.Flag {
	return append(
		a.flowgraphArgs.BuildFlags(),
		a.expectRevisionFlag(),
		&cli.StringFlag{
			Name:        "type",
			Usage:       "node type (tcp-port, local-port, step, ...)",
			Required:    true,
			Destination: &a.typeID,
		},
		&cli.GenericFlag{Name: "param", Usage: "parameter key=value (repeatable)", Value: &a.params},
		&cli.StringSliceFlag{Name: "in", Usage: "input port name:type (repeatable)", Destination: &a.inputs},
		&cli.StringSliceFlag{
			Name:        "out",
			Usage:       "output port name:type[:condition] (repeatable)",
			Destination: &a.outputs,
		},
		&cli.StringFlag{Name: "prompt", Usage: "Step prompt", Destination: &a.prompt},
		&cli.StringSliceFlag{Name: "skill", Usage: "Step skill name (repeatable)", Destination: &a.skills},
		&cli.StringFlag{Name: "device", Usage: "place the node on this Device object key", Destination: &a.device},
		&cli.StringFlag{Name: "actor", Usage: "place the Step on this actor object key", Destination: &a.actor},
		&cli.StringFlag{Name: "template", Usage: "start an actor from this template per activation", Destination: &a.template},
		&cli.StringFlag{Name: "object", Usage: "bind the node to this Space object key", Destination: &a.object},
		&cli.StringFlag{Name: "target-file", Usage: "Step Target file in protobuf JSON format", Destination: &a.targetFile},
		&cli.UintFlag{Name: "max-visits", Usage: "Step visit bound (zero is unlimited)", Destination: &a.maxVisits},
		&cli.Uint64Flag{Name: "max-spend", Usage: "Step spend bound (zero is unlimited)", Destination: &a.maxSpend},
		&cli.StringSliceFlag{Name: "effect", Usage: "mark Step side-effect kind: model, spend, external (repeatable)", Destination: &a.effects},
		&cli.StringFlag{Name: "effect-summary", Usage: "describe what an effectful Step does externally", Destination: &a.effectSummary},
		&cli.StringFlag{Name: "capture-source", Usage: "mark Step as a capture from this source", Destination: &a.captureSource},
		&cli.StringFlag{Name: "capture-summary", Usage: "describe what a capture Step collects", Destination: &a.captureSummary},
		&cli.BoolFlag{Name: "keyed", Usage: "Step holds one running activation per arrival key", Destination: &a.keyed},
		&cli.StringFlag{Name: "subgraph", Usage: "run this Flowgraph object key as the Step, matching ports by name", Destination: &a.subgraph},
		&cli.GenericFlag{Name: "need-label", Usage: "let a Device with this label key=value take the node (repeatable)", Value: &a.needLabels},
		&cli.Uint64Flag{Name: "need-milli-cpu", Usage: "CPU a Device must reserve for the node, in milli-cores", Destination: &a.needMilliCPU},
		&cli.Uint64Flag{Name: "need-memory", Usage: "memory a Device must reserve for the node, in bytes", Destination: &a.needMemory},
		&cli.UintFlag{Name: "replicas", Usage: "Devices that each take a copy of the node (default: 1)", Destination: &a.replicas},
		&cli.BoolFlag{
			Name:        "reads",
			Usage:       "bind the object as a read that holds nothing (default for os/system)",
			Destination: &a.reads,
		},
	)
}

// Run builds the node from its flags and applies it in one edit.
func (a *flowgraphNodeSetArgs) Run(c *cli.Context) error {
	// Require the node ID and at most one placement.
	if c.NArg() != 1 {
		return errors.New("node set requires <node-id>")
	}
	id := c.Args().First()
	placement, err := a.buildPlacement()
	if err != nil {
		return err
	}

	// An os/system node reads its release unless told otherwise.
	if !c.IsSet("reads") && a.typeID == os_system.NodeTypeID {
		a.reads = true
	}

	// Build the node from its flags.
	node, err := a.buildNode()
	if err != nil {
		return err
	}
	req := &flowgraph.UpdateFlowgraphRequest{SetNodes: map[string]*flowgraph.FlowgraphNode{id: node}}

	// Place the node in the same edit when requested.
	if placement.GetObjectKey() != "" {
		req.SetPlacements = map[string]*flowgraph.FlowgraphPlacements{id: {Copies: []*flowgraph.FlowgraphPlacement{placement}}}
	}
	return a.update(c, req)
}

// buildNode converts the flags into a node.
func (a *flowgraphNodeSetArgs) buildNode() (*flowgraph.FlowgraphNode, error) {
	// Parse the parameters.
	node := &flowgraph.FlowgraphNode{TypeId: a.typeID, ObjectKey: a.object, Reads: a.reads}
	var err error
	node.Parameters, err = parsePairs("parameter", a.params)
	if err != nil {
		return nil, err
	}
	requirements, err := a.buildRequirements()
	if err != nil {
		return nil, err
	}
	if requirements != nil {
		node.RequirementsPresence = &flowgraph.FlowgraphNode_Requirements{Requirements: requirements}
	}

	// Parse the ports in flag order.
	for _, spec := range a.inputs.Value() {
		port, err := parsePort(spec, flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)
		if err != nil {
			return nil, err
		}
		node.Ports = append(node.Ports, port)
	}
	for _, spec := range a.outputs.Value() {
		port, err := parsePort(spec, flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)
		if err != nil {
			return nil, err
		}
		node.Ports = append(node.Ports, port)
	}

	// Attach the Step instructions to a Step node.
	if a.typeID == flowgraph.StepNodeTypeID {
		step := &flowgraph.FlowgraphStep{Prompt: a.prompt, Keyed: a.keyed, CompositeFlowgraphKey: a.subgraph}
		if a.maxVisits > uint(^uint32(0)) {
			return nil, errors.New("--max-visits exceeds uint32")
		}
		if a.maxVisits != 0 || a.maxSpend != 0 {
			step.Bound = &flowgraph.FlowgraphBound{MaxVisits: uint32(a.maxVisits), MaxSpend: a.maxSpend}
		}
		for _, skill := range a.skills.Value() {
			step.Skills = append(step.Skills, &flowgraph.FlowgraphSkill{Name: skill})
		}
		effect, err := parseStepEffect(a.effects.Value(), a.effectSummary)
		if err != nil {
			return nil, err
		}
		step.Effect = effect
		if strings.TrimSpace(a.captureSource) != "" || strings.TrimSpace(a.captureSummary) != "" {
			step.Capture = &flowgraph.FlowgraphCapture{
				Source:  strings.TrimSpace(a.captureSource),
				Summary: strings.TrimSpace(a.captureSummary),
			}
		}
		node.StepPresence = &flowgraph.FlowgraphNode_Step{Step: step}
	}

	// Keyed delivery, effect, and capture declarations apply only to Steps.
	if a.keyed && a.typeID != flowgraph.StepNodeTypeID {
		return nil, errors.New("--keyed requires --type step")
	}
	if (len(a.effects.Value()) != 0 || a.effectSummary != "") && a.typeID != flowgraph.StepNodeTypeID {
		return nil, errors.New("--effect and --effect-summary require --type step")
	}
	if (strings.TrimSpace(a.captureSource) != "" || strings.TrimSpace(a.captureSummary) != "") && a.typeID != flowgraph.StepNodeTypeID {
		return nil, errors.New("--capture-source and --capture-summary require --type step")
	}
	if a.subgraph != "" && (a.typeID != flowgraph.StepNodeTypeID || a.targetFile != "") {
		return nil, errors.New("--subgraph requires --type step without --target-file")
	}

	// Decode the execution definition without rebuilding its controller config.
	if a.targetFile != "" {
		if a.typeID != flowgraph.StepNodeTypeID {
			return nil, errors.New("--target-file requires --type step")
		}
		data, err := os.ReadFile(a.targetFile)
		if err != nil {
			return nil, errors.Wrap(err, "read Step Target")
		}
		target := &forge_target.Target{}
		if err := target.UnmarshalJSON(data); err != nil {
			return nil, errors.Wrap(err, "decode Step Target")
		}
		node.GetStep().Target = target
	}
	return node, nil
}

// buildRequirements converts the flags into the node's requirements, or nil when
// none is set.
func (a *flowgraphNodeSetArgs) buildRequirements() (*flowgraph.FlowgraphRequirements, error) {
	// Parse the labels and bound the replica count.
	labels, err := parsePairs("label", a.needLabels)
	if err != nil {
		return nil, err
	}
	if a.replicas > uint(^uint32(0)) {
		return nil, errors.New("--replicas exceeds uint32")
	}

	// Leave the requirements unset when every flag is.
	requirements := &flowgraph.FlowgraphRequirements{
		MatchLabels: labels,
		MilliCpu:    a.needMilliCPU,
		MemoryBytes: a.needMemory,
		Replicas:    uint32(a.replicas),
	}
	if requirements.SizeVT() == 0 {
		return nil, nil
	}
	return requirements, nil
}

// parsePairs parses key=value flags into a map, or nil without any. what names
// one in an error.
func parsePairs(what string, pairs []string) (map[string]string, error) {
	var parsed map[string]string
	for _, pair := range pairs {
		key, value, found := strings.Cut(pair, "=")
		if !found {
			return nil, errors.Errorf("%s %q must have the form key=value", what, pair)
		}
		if parsed == nil {
			parsed = make(map[string]string, len(pairs))
		}
		parsed[key] = value
	}
	return parsed, nil
}

// parsePort parses name:type, with an optional :condition on outputs.
func parsePort(spec string, direction flowgraph.FlowgraphPortDirection) (*flowgraph.FlowgraphPort, error) {
	// Split the name, the type, and an output's condition.
	parts := strings.SplitN(spec, ":", 3)
	if len(parts) < 2 || (len(parts) == 3 && direction != flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT) {
		return nil, errors.Errorf("port %q must have the form name:type", spec)
	}
	port := &flowgraph.FlowgraphPort{Name: parts[0], Direction: direction, TypeId: parts[1]}
	if len(parts) == 3 {
		port.Condition = parts[2]
	}
	return port, nil
}

// flowgraphConnectArgs adds or replaces one connection.
type flowgraphConnectArgs struct {
	flowgraphArgs
	from string
	to   string
}

// BuildFlags returns the connect flags.
func (a *flowgraphConnectArgs) BuildFlags() []cli.Flag {
	return append(
		a.flowgraphArgs.BuildFlags(),
		a.expectRevisionFlag(),
		&cli.StringFlag{Name: "from", Usage: "output node.port", Required: true, Destination: &a.from},
		&cli.StringFlag{Name: "to", Usage: "input node.port", Required: true, Destination: &a.to},
	)
}

// Run applies the connection identified by the argument.
func (a *flowgraphConnectArgs) Run(c *cli.Context) error {
	// Parse the connection ID and both endpoints.
	if c.NArg() != 1 {
		return errors.New("connect requires <connection-id>")
	}
	outNode, outPort, okOut := strings.Cut(a.from, ".")
	inNode, inPort, okIn := strings.Cut(a.to, ".")
	if !okOut || !okIn {
		return errors.New("--from and --to must have the form node.port")
	}
	conn := &flowgraph.FlowgraphConnection{OutputNode: outNode, OutputPort: outPort, InputNode: inNode, InputPort: inPort}
	return a.update(c, &flowgraph.UpdateFlowgraphRequest{
		SetConnections: map[string]*flowgraph.FlowgraphConnection{c.Args().First(): conn},
	})
}

// buildFlowgraphConnectCommand builds the connect subcommand.
func buildFlowgraphConnectCommand() *cli.Command {
	args := &flowgraphConnectArgs{}
	return &cli.Command{
		Name:      "connect",
		Usage:     "connect an output port to an input port",
		ArgsUsage: "<connection-id>",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// buildFlowgraphDisconnectCommand builds the disconnect subcommand.
func buildFlowgraphDisconnectCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:      "disconnect",
		Usage:     "remove connections",
		ArgsUsage: "<connection-id>...",
		Flags:     append(args.BuildFlags(), args.expectRevisionFlag()),
		Action: func(c *cli.Context) error {
			// Remove every specified connection in one edit.
			if c.NArg() == 0 {
				return errors.New("disconnect requires at least one <connection-id>")
			}
			return args.update(c, &flowgraph.UpdateFlowgraphRequest{RemoveConnectionIds: c.Args().Slice()})
		},
	}
}

// buildFlowgraphHistoryCommand builds the history subcommand.
func buildFlowgraphHistoryCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:  "history",
		Usage: "list a Flowgraph's revisions from the Space changelog, oldest first",
		Flags: args.BuildFlags(),
		Action: func(c *cli.Context) error {
			// Read the retained history through the Flowgraph Resource.
			svc, _, cleanup, err := args.mountResource(c)
			if err != nil {
				return err
			}
			defer cleanup()
			resp, err := svc.ListFlowgraphChanges(c.Context, &flowgraph.ListFlowgraphChangesRequest{})
			if err != nil {
				return errors.Wrap(err, "list flowgraph changes")
			}

			// Print documents in the requested format, newest first.
			if args.output == "json" || args.output == "yaml" {
				data, err := resp.MarshalJSON()
				if err != nil {
					return errors.Wrap(err, "marshal flowgraph changes")
				}
				return formatOutput(data, args.output)
			}

			// Explain a Space that keeps no history.
			if resp.GetChangelogDisabled() {
				os.Stdout.WriteString("This Space does not keep a changelog, so its Flowgraphs have no history.\n" +
					"Turn it on with: spacewave space settings --changelog on\n")
				return nil
			}

			// Print one row per revision, oldest first.
			rows := [][]string{{"SEQNO", "CHANGE"}}
			for _, change := range slices.Backward(resp.GetChanges()) {
				rows = append(rows, []string{strconv.FormatUint(change.GetSeqno(), 10), describeChange(change)})
			}
			writeTable(os.Stdout, "", rows)
			if !resp.GetComplete() {
				os.Stdout.WriteString("Older revisions are no longer in the Space changelog.\n")
			}
			return nil
		},
	}
}

// buildFlowgraphRestoreCommand builds the restore subcommand.
func buildFlowgraphRestoreCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:      "restore",
		Usage:     "restore an earlier Flowgraph revision from the Space changelog as a new revision",
		ArgsUsage: "<seqno>",
		Flags:     append(args.BuildFlags(), args.expectRevisionFlag()),
		Action: func(c *cli.Context) error {
			// Parse the target changelog seqno from the first positional argument.
			if c.NArg() != 1 {
				return errors.New("restore requires <seqno> from flowgraph history")
			}
			seqno, err := strconv.ParseUint(strings.TrimSpace(c.Args().First()), 10, 64)
			if err != nil || seqno == 0 {
				return errors.Errorf("invalid changelog seqno %q", c.Args().First())
			}

			// Restore the selected revision through the Flowgraph Resource.
			svc, key, cleanup, err := args.mountResource(c)
			if err != nil {
				return err
			}
			defer cleanup()
			resp, err := svc.RestoreFlowgraphRevision(c.Context, &flowgraph.RestoreFlowgraphRevisionRequest{
				TargetSeqno:      seqno,
				ExpectedRevision: args.expectRevision,
			})
			if err != nil {
				return errors.Wrap(err, "restore flowgraph revision")
			}
			if err := args.writeSnapshot(key, resp.GetSnapshot()); err != nil || !resp.GetStale() {
				return err
			}
			stale := &flowgraph.StaleRevisionError{Expected: args.expectRevision, Current: resp.GetSnapshot()}
			return errors.Wrap(stale, "restore refused, showing the current flowgraph")
		},
	}
}

// describeChange summarizes one revision.
func describeChange(change *flowgraph.FlowgraphChange) string {
	// Describe the creation, or list a rename.
	edit := change.GetEdit()
	var parts []string
	switch {
	case change.GetCreated():
		parts = append(parts, "create "+strconv.Quote(edit.GetName()))
	case edit.Name != nil:
		parts = append(parts, "name "+strconv.Quote(edit.GetName()))
	}

	// List the node and connection edits.
	parts = appendEdit(parts, "+node", slices.Sorted(maps.Keys(edit.GetSetNodes())))
	parts = appendEdit(parts, "-node", edit.GetRemoveNodeIds())
	parts = appendEdit(parts, "+connection", slices.Sorted(maps.Keys(edit.GetSetConnections())))
	parts = appendEdit(parts, "-connection", edit.GetRemoveConnectionIds())

	// List the placement edits with each destination.
	var placed []string
	for _, id := range slices.Sorted(maps.Keys(edit.GetSetPlacements())) {
		placed = append(placed, id+"@"+describePlacements(edit.GetSetPlacements()[id]))
	}
	parts = appendEdit(parts, "+placement", placed)
	parts = appendEdit(parts, "-placement", edit.GetRemovePlacementNodeIds())
	return strings.Join(parts, "; ")
}

// appendEdit appends "label id,id" when ids is not empty.
func appendEdit(parts []string, label string, ids []string) []string {
	if len(ids) == 0 {
		return parts
	}
	return append(parts, label+" "+strings.Join(ids, ","))
}

// describeBindingState returns a binding's state: BOUND, UNREGISTERED,
// UNAVAILABLE, or UNBOUND.
func describeBindingState(binding *flowgraph.FlowgraphBinding) string {
	if binding.GetObjectKey() == "" {
		return strings.TrimPrefix(flowgraph.FlowgraphBindingState_FLOWGRAPH_BINDING_STATE_UNBOUND.String(), bindingStatePrefix)
	}
	return strings.TrimPrefix(binding.GetState().String(), bindingStatePrefix)
}

// bindingStatePrefix is the prefix of every FlowgraphBindingState name.
const bindingStatePrefix = "FLOWGRAPH_BINDING_STATE_"

// describePorts lists ports as direction name:type.
func describePorts(nodePorts []*flowgraph.FlowgraphPort) string {
	var ports []string
	for _, port := range nodePorts {
		prefix := "in "
		if port.GetDirection() == flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT {
			prefix = "out "
		}
		desc := prefix + port.GetName() + ":" + port.GetTypeId()
		if port.GetCondition() != "" {
			desc += " if " + port.GetCondition()
		}
		ports = append(ports, desc)
	}
	return strings.Join(ports, ", ")
}

// describePlacement returns the placement kind and destination.
func describePlacement(placement *flowgraph.FlowgraphPlacement) string {
	switch placement.GetKind() {
	case flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE:
		return "device " + placement.GetObjectKey()
	case flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR:
		return "actor " + placement.GetObjectKey()
	case flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR_TEMPLATE:
		return "template " + placement.GetObjectKey()
	default:
		return ""
	}
}

// placementFlags returns the flags shared by node set and node place.
func (a *flowgraphNodeSetArgs) placementFlags() []cli.Flag {
	return append(a.flowgraphArgs.BuildFlags(),
		a.expectRevisionFlag(),
		&cli.StringFlag{Name: "device", Usage: "Device object key", Destination: &a.device},
		&cli.StringFlag{Name: "actor", Usage: "actor object key", Destination: &a.actor},
		&cli.StringFlag{Name: "template", Usage: "actor template object key", Destination: &a.template},
	)
}

// buildPlacement selects one placement, leaving it absent when no flag is set.
func (a *flowgraphNodeSetArgs) buildPlacement() (*flowgraph.FlowgraphPlacement, error) {
	// Require at most one destination across the supported kinds.
	var placement *flowgraph.FlowgraphPlacement
	for _, candidate := range []*flowgraph.FlowgraphPlacement{
		{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE, ObjectKey: a.device},
		{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR, ObjectKey: a.actor},
		{Kind: flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR_TEMPLATE, ObjectKey: a.template},
	} {
		if candidate.GetObjectKey() == "" {
			continue
		}
		if placement != nil {
			return nil, errors.New("--device, --actor and --template are mutually exclusive")
		}
		placement = candidate
	}
	return placement, nil
}

// place changes the placement of an existing node without replacing its body.
func (a *flowgraphNodeSetArgs) place(c *cli.Context) error {
	// Require one node and one placement before opening the graph.
	if c.NArg() != 1 {
		return errors.New("node place requires <node-id>")
	}
	placement, err := a.buildPlacement()
	if err != nil {
		return err
	}
	if placement == nil {
		return errors.New("node place requires --device, --actor or --template")
	}

	// Change just the node's graph edge.
	return a.update(c, &flowgraph.UpdateFlowgraphRequest{
		SetPlacements: map[string]*flowgraph.FlowgraphPlacements{
			c.Args().First(): {Copies: []*flowgraph.FlowgraphPlacement{placement}},
		},
	})
}

// describePlacements lists every destination of a node in canonical order.
func describePlacements(group *flowgraph.FlowgraphPlacements) string {
	destinations := make([]string, 0, len(group.GetCopies()))
	for _, placement := range group.GetCopies() {
		destinations = append(destinations, describePlacement(placement))
	}
	return strings.Join(destinations, ", ")
}

// rawStringSlice collects repeatable CLI flag values without splitting on commas.
type rawStringSlice []string

// Set appends one verbatim flag value.
func (s *rawStringSlice) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// String formats the collected values for help output.
func (s *rawStringSlice) String() string {
	return strings.Join(*s, " ")
}

// parseStepEffect builds a FlowgraphEffect from --effect and --effect-summary
// flags, returning nil when neither is set.
func parseStepEffect(rawKinds []string, summary string) (*flowgraph.FlowgraphEffect, error) {
	if len(rawKinds) == 0 && summary == "" {
		return nil, nil
	}
	effect := &flowgraph.FlowgraphEffect{Summary: summary}
	for _, raw := range rawKinds {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "model":
			effect.Kinds = append(effect.Kinds, flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL)
		case "spend":
			effect.Kinds = append(effect.Kinds, flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND)
		case "external":
			effect.Kinds = append(effect.Kinds, flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL)
		default:
			return nil, errors.Errorf("unknown --effect kind %q (want model, spend, or external)", raw)
		}
	}
	return effect, nil
}
