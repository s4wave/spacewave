//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// flowgraphRunArgs selects a run and adapts its operations to the daemon.
type flowgraphRunArgs struct {
	flowgraphArgs
	// action selects the run operation.
	action string
	// cluster is the Cluster that receives the run's Job.
	cluster string
	// worker optionally restricts the Job to one Worker.
	worker string
	// workerPeer selects a Device peer linked to the placed Worker.
	workerPeer string
	// standing finds or creates the graph's standing run.
	standing bool
	// nodeID restricts clear-paused to one Step node ID.
	nodeID string
	// branchKey restricts clear-paused to one arrival key.
	branchKey string
	// dropArrivals drops queued arrivals for cleared paused branches.
	dropArrivals bool
	// includeGatePaused allows clear-paused to clear gate-paused branches.
	includeGatePaused bool
	// clearResult records counts from the latest clear-paused transaction.
	clearResult flowgraph_run.ClearPausedResult
	// pruneRetain is the number of newest sequence Tasks prune-history keeps.
	pruneRetain int
	// pruneDryRun makes prune-history report eligible Tasks without modifying state.
	pruneDryRun bool
	// approveEffects lists effectful Step node IDs explicitly approved to rerun.
	approveEffects cli.StringSlice
	// keepPaused lists effectful Step node IDs explicitly kept paused on resume.
	keepPaused cli.StringSlice
	// extraVisits grants additional visits as repeatable <node-id>=<count> flags.
	extraVisits rawStringSlice
	// reuseCaptures lists capture Step node IDs explicitly reused on resume.
	reuseCaptures cli.StringSlice
	// newCaptures lists capture Step node IDs explicitly taking a new capture.
	newCaptures cli.StringSlice
	// pauseMode selects finish or cancel for in-flight Steps when pausing.
	pauseMode string
	// pauseReason optionally describes why the run is being paused.
	pauseReason string
	// pauseResult records the safe point returned by the latest pause transaction.
	pauseResult *flowgraph.FlowgraphRunPause
}

// BuildFlags returns the run command's daemon and placement flags.
func (a *flowgraphRunArgs) BuildFlags() []cli.Flag {
	// Include the common Space and placement flags shared by run commands.
	flags := append(a.flowgraphArgs.BuildFlags(),
		&cli.BoolFlag{Name: "standing", Usage: "find or create the Flowgraph standing run", Destination: &a.standing},
		&cli.StringFlag{Name: "cluster", Usage: "Cluster object key for a new run", Destination: &a.cluster},
		&cli.StringFlag{Name: "worker", Usage: "place a new run on this Worker object key", Destination: &a.worker},
		&cli.StringFlag{Name: "peer-id", Usage: "placed Worker peer (default: this session)", Destination: &a.workerPeer},
	)

	// Expose resume/preview choices, branch-clearing, or history-pruning flags on their actions.
	switch a.action {
	case "pause":
		flags = append(flags,
			&cli.StringFlag{Name: "mode", Value: "finish", Usage: "in-flight step handling: finish or cancel", Destination: &a.pauseMode},
			&cli.StringFlag{Name: "reason", Usage: "optional reason recorded with the pause", Destination: &a.pauseReason},
		)
	case "preview", "resume":
		flags = append(flags,
			&cli.StringSliceFlag{Name: "approve-effect", Usage: "approve rerunning this effectful Step node ID (repeatable)", Destination: &a.approveEffects},
			&cli.StringSliceFlag{Name: "keep-paused", Usage: "keep this effectful Step node ID paused during resume (repeatable)", Destination: &a.keepPaused},
			&cli.GenericFlag{Name: "extra-visits", Usage: "grant additional visits as <node-id>=<count> (repeatable)", Value: &a.extraVisits},
			&cli.StringSliceFlag{Name: "reuse-capture", Usage: "reuse the prior capture for this capture Step node ID (repeatable)", Destination: &a.reuseCaptures},
			&cli.StringSliceFlag{
				Name:        "new-capture",
				Usage:       "take a new capture for this capture Step node ID and mark dependents stale (repeatable)",
				Destination: &a.newCaptures,
			},
		)
	case "clear-paused":
		flags = append(flags,
			&cli.StringFlag{Name: "node", Usage: "clear paused branches only on this Step node ID", Destination: &a.nodeID},
			&cli.StringFlag{Name: "key", Usage: "clear paused branches only for this arrival key", Destination: &a.branchKey},
			&cli.BoolFlag{Name: "drop-arrivals", Usage: "drop queued arrivals belonging to the cleared paused branches", Destination: &a.dropArrivals},
			&cli.BoolFlag{Name: "include-gate-paused", Usage: "also clear branches paused on a closed FlowgraphGate", Destination: &a.includeGatePaused},
		)
	case "prune-history":
		flags = append(flags,
			&cli.IntFlag{
				Name:        "retain",
				Value:       flowgraph_run.DefaultPruneRetainTasks,
				Usage:       "number of newest sequence activation Tasks to keep",
				Destination: &a.pruneRetain,
			},
			&cli.BoolFlag{Name: "dry-run", Usage: "report prunable settled Tasks without writing or deleting", Destination: &a.pruneDryRun},
		)
	}
	return flags
}

// Run creates, resumes, cancels or reads a run through the granting daemon
// session.
func (a *flowgraphRunArgs) Run(c *cli.Context) error {
	// Require one run key before mounting the session.
	if c.NArg() != 1 && (a.action != "start" || !a.standing || c.NArg() != 0) {
		return errors.New("one Flowgraph run object key is required")
	}
	key := c.Args().First()
	if a.standing {
		if a.action != "start" {
			return errors.New("--standing applies only to run start")
		}
		derived := flowgraph_run.StandingRunKey(a.key)
		if key != "" && key != derived {
			return errors.New("standing run key must be " + derived)
		}
		key = derived
	}
	if a.action == "start" && (a.cluster == "" || a.key == "") {
		return errors.New("start requires --cluster and --flowgraph")
	}

	// Read-only commands and multi-transaction history pruning borrow the engine directly.
	if a.action == "show" || a.action == "tasks" || a.action == "watch" || a.action == "preview" {
		return a.read(c, key)
	}
	if a.action == "prune-history" {
		return a.pruneHistory(c, key)
	}

	// Commit the durable run transition and report clear-paused counts.
	if err := a.commit(c, key, func(ctx context.Context, tx world.WorldState, sender peer.ID) error {
		return a.apply(ctx, tx, sender, key)
	}); err != nil {
		return err
	}
	if a.action == "clear-paused" {
		_, err := fmt.Fprintf(
			os.Stderr,
			"cleared %d paused branches, dropped %d arrivals\n",
			a.clearResult.ClearedBranches,
			a.clearResult.DroppedArrivals,
		)
		return err
	}
	if a.action == "pause" && a.pauseResult != nil {
		_, err := fmt.Fprintf(
			os.Stderr,
			"safe point: %s (reached=%v)\n",
			a.pauseResult.GetSafePoint(),
			a.pauseResult.GetSafePointReached(),
		)
		return err
	}
	return nil
}

// commit applies a transaction that creates, resumes or cancels the run key,
// as the initiating session's peer, then approves the run's process binding in
// that session's Space runtime and prints key. It sets a.spaceID to the ID of the
// selected Space before it calls apply.
func (a *flowgraphArgs) commit(c *cli.Context, key string, apply func(ctx context.Context, tx world.WorldState, sender peer.ID) error) error {
	// Connect to the daemon before borrowing the initiating session.
	return withDaemonClient(c.Context, c, a.statePath, func(client *sdkClient) error {
		// Borrow the initiating session and resolve its Space.
		idx, err := sessionIndexFromInt(a.sessionIdx)
		if err != nil {
			return err
		}
		session, err := client.mountSession(c.Context, idx)
		if err != nil {
			return err
		}
		defer session.Release()
		sid, err := client.resolveSpaceID(c.Context, session, a.spaceID)
		if err != nil {
			return err
		}
		a.spaceID = sid

		// Mount the Space and its World engine under that session's capability.
		space, releaseSpace, err := client.mountSpace(c.Context, session, sid)
		if err != nil {
			return err
		}
		defer releaseSpace()
		engine, releaseEngine, err := client.accessWorldEngine(c.Context, space)
		if err != nil {
			return err
		}
		defer releaseEngine()

		// Apply the durable run transition in one transaction.
		info, err := session.GetSessionInfo(c.Context)
		if err != nil {
			return err
		}
		sender, err := peer.IDB58Decode(info.GetPeerId())
		if err != nil {
			return err
		}
		err = world.ExecTransaction(c.Context, engine, true, func(ctx context.Context, tx world.WorldState) error {
			return apply(ctx, tx, sender)
		})
		if err != nil {
			return err
		}

		// Persist execution approval for this session's Space runtime.
		contents, releaseContents, err := client.mountSpaceContents(c.Context, space)
		if err != nil {
			return errors.Wrap(err, "run committed; mount its process binding")
		}
		defer releaseContents()
		if _, err := contents.SetProcessBinding(c.Context, &s4wave_space.SetProcessBindingRequest{
			ObjectKey: key, TypeId: flowgraph.FlowgraphRunTypeID, Approved: true,
		}); err != nil {
			return errors.Wrap(err, "run committed; approve its process binding")
		}
		_, err = io.WriteString(os.Stdout, key+"\n")
		return err
	})
}

// read prints generated run or Task JSON and watches committed run revisions.
func (a *flowgraphRunArgs) read(c *cli.Context, key string) error {
	// Borrow the World engine for the whole read or watch.
	engine, release, err := a.mountEngine(c)
	if err != nil {
		return err
	}
	defer release()

	// Emit each committed run snapshot, waiting on the World's revision watch.
	ws := world.NewEngineWorldState(engine, false)
	for {
		run, rev, err := flowgraph.ReadFlowgraphRun(c.Context, ws, key)
		if err != nil {
			return err
		}
		if a.action == "tasks" {
			return a.writeTasks(c.Context, ws, run)
		}
		if a.action == "preview" {
			return a.writePreview(c.Context, ws, key)
		}
		data, err := run.MarshalJSON()
		if err != nil {
			return err
		}
		if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
			return err
		}
		if a.action != "watch" || run.GetState() != flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
			return nil
		}
		if _, err := engine.WaitObjectRev(c.Context, key, rev+1, false); err != nil {
			return err
		}
	}
}

// writeTasks prints each activation's typed Task with its World object key,
// after the newest settled Task of each Step of a standing run. A composite
// Step's activation has a child run in place of a Task and prints its key.
func (a *flowgraphRunArgs) writeTasks(ctx context.Context, ws world.WorldState, run *flowgraph.FlowgraphRun) error {
	// List the settled activations in node order, then the run's own.
	settled := run.GetSettled()
	activations := make([]*flowgraph.FlowgraphActivation, 0, len(settled)+len(run.GetActivations()))
	for _, id := range slices.Sorted(maps.Keys(settled)) {
		activations = append(activations, settled[id])
	}
	activations = append(activations, run.GetActivations()...)

	// Print what each activation started.
	for _, activation := range activations {
		// Print the child run of a composite Step.
		if key := activation.GetChildRunKey(); key != "" {
			if _, err := io.WriteString(os.Stdout, `{"childRunKey":`+strconv.Quote(key)+"}\n"); err != nil {
				return err
			}
			continue
		}

		// Read and encode the Task through Forge's production lookup API.
		key := activation.GetTaskKey()
		task, err := forge_task.LookupTaskBody(ctx, ws, key)
		if err != nil {
			return err
		}
		data, err := task.MarshalJSON()
		if err != nil {
			return err
		}
		if _, err := io.WriteString(os.Stdout, `{"taskKey":`+strconv.Quote(key)+`,"task":`+string(data)+"}\n"); err != nil {
			return err
		}
	}
	return nil
}

// pruneHistory runs bounded settled-Task pruning on a standing run.
func (a *flowgraphRunArgs) pruneHistory(c *cli.Context, key string) error {
	// Validate the retention bound and borrow the Space World engine.
	if a.pruneRetain < 0 {
		return errors.New("--retain must be >= 0")
	}
	engine, release, err := a.mountEngine(c)
	if err != nil {
		return err
	}
	defer release()

	// Run bounded read and write slices, reporting partial counts even on error.
	res, err := flowgraph_run.PruneStandingHistory(c.Context, engine, key, flowgraph_run.PruneHistoryOptions{
		Retain: a.pruneRetain,
		DryRun: a.pruneDryRun,
	})
	if err != nil {
		if res.PrunedTasks > 0 || res.PrunedObjects > 0 {
			_, _ = fmt.Fprintf(
				os.Stderr,
				"partial: total=%d eligible=%d pruned_tasks=%d pruned_objects=%d skipped_pinned=%d skipped_unsettled=%d "+
					"skipped_external=%d skipped_non_seq=%d watermark=%d dry_run=%v\n",
				res.TotalTasks,
				res.EligibleTasks,
				res.PrunedTasks,
				res.PrunedObjects,
				res.SkippedPinned,
				res.SkippedUnsettled,
				res.SkippedExternalRef,
				res.SkippedNonSequence,
				res.WatermarkSeq,
				a.pruneDryRun,
			)
		}
		return err
	}
	if _, err := io.WriteString(os.Stdout, key+"\n"); err != nil {
		return err
	}
	_, err = fmt.Fprintf(
		os.Stderr,
		"total=%d eligible=%d pruned_tasks=%d pruned_objects=%d skipped_pinned=%d skipped_unsettled=%d skipped_external=%d skipped_non_seq=%d watermark=%d dry_run=%v\n",
		res.TotalTasks,
		res.EligibleTasks,
		res.PrunedTasks,
		res.PrunedObjects,
		res.SkippedPinned,
		res.SkippedUnsettled,
		res.SkippedExternalRef,
		res.SkippedNonSequence,
		res.WatermarkSeq,
		a.pruneDryRun,
	)
	return err
}

// buildFlowgraphRunCommand builds commands for the durable run and its binding.
func buildFlowgraphRunCommand() *cli.Command {
	// Keep every command's mutable flag destinations independent.
	group := &cli.Command{Name: "run", Usage: "start, read, resume and cancel Flowgraph runs"}
	for _, spec := range [][2]string{
		{"start", "create a run and approve its local process binding"},
		{"show", "show a run as protobuf JSON"},
		{"tasks", "show the run's activation Tasks, and each Step's last one on a standing run, as protobuf JSON"},
		{"watch", "watch run revisions until it pauses or completes"},
		{"pause", "pause a running or paused run at a safe point, finishing or canceling in-flight Steps"},
		{"preview", "compare a run's pinned graph revision with the current revision before resuming"},
		{"resume", "resume a paused run on the current graph revision, or move a standing run onto it"},
		{"clear-paused", "clear matching paused branches and optionally drop their queued arrivals"},
		{"prune-history", "prune settled retired Forge Tasks beyond the retention tail on a standing run"},
		{"cancel", "end a run, cancelling its running Steps and writing none of their outputs"},
	} {
		args := &flowgraphRunArgs{action: spec[0]}
		group.Subcommands = append(group.Subcommands, &cli.Command{
			Name: spec[0], Usage: spec[1], ArgsUsage: "<run-object-key>",
			Flags: args.BuildFlags(), Action: args.Run,
		})
	}
	group.Subcommands = append(group.Subcommands, buildFlowgraphRunValueCommand())
	return group
}

// buildFlowgraphRunValueCommand builds the run value subcommand.
func buildFlowgraphRunValueCommand() *cli.Command {
	args := &flowgraphArgs{}
	return &cli.Command{
		Name:      "value",
		Usage:     "show the newest value a run carries on a connection as protobuf JSON",
		ArgsUsage: "<run-object-key> <connection-id>",
		Flags:     args.BuildFlags(),
		Action: func(c *cli.Context) error {
			// Mount the Flowgraph the run executes.
			if c.NArg() != 2 {
				return errors.New("value requires <run-object-key> <connection-id>")
			}
			svc, _, cleanup, err := args.mountResourceOr(c, func(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
				run, _, err := flowgraph.ReadFlowgraphRun(ctx, world.NewEngineWorldState(engine, false), c.Args().Get(0))
				return run.GetFlowgraphKey(), err
			})
			if err != nil {
				return err
			}
			defer cleanup()

			// Read the newest value from the watch.
			ctx, cancel := context.WithCancel(c.Context)
			defer cancel()
			stream, err := svc.WatchFlowgraphValue(ctx, &flowgraph.WatchFlowgraphValueRequest{
				RunKey: c.Args().Get(0), ConnectionId: c.Args().Get(1),
			})
			if err != nil {
				return errors.Wrap(err, "watch value")
			}
			resp, err := stream.Recv()
			if err != nil {
				return errors.Wrap(err, "read value")
			}

			// Show text as text beside the encoded message.
			data, err := resp.MarshalJSON()
			if err != nil {
				return err
			}
			if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
				return err
			}
			if resp.GetData() && utf8.Valid(resp.GetPreview()) {
				_, err = os.Stdout.Write(append(resp.GetPreview(), '\n'))
			}
			return err
		},
	}
}

// runPlacement restricts a run to workerKey as peerID, or as sender when peerID is
// empty. Without a Worker it returns nil, which lets the Cluster choose one.
func runPlacement(workerKey, peerID string, sender peer.ID) *forge_worker.Placement {
	if workerKey == "" {
		return nil
	}
	if peerID == "" {
		peerID = sender.String()
	}
	return &forge_worker.Placement{WorkerObjectKey: workerKey, PeerId: peerID}
}

// apply changes the run in the granting session's World transaction.
func (a *flowgraphRunArgs) apply(ctx context.Context, tx world.WorldState, sender peer.ID, key string) error {
	// Resume, clear paused branches, or cancel a run without changing placement.
	switch a.action {
	case "pause":
		mode, err := parsePauseMode(a.pauseMode)
		if err != nil {
			return err
		}
		resp, err := flowgraph_run.PauseRunWithOptions(ctx, tx, &flowgraph.PauseFlowgraphRunRequest{
			RunKey: key,
			Mode:   mode,
			Reason: a.pauseReason,
		})
		if err != nil {
			return err
		}
		a.pauseResult = resp.GetPause()
		return nil
	case "resume":
		decisions, extras, captures, err := a.parseResumeChoices()
		if err != nil {
			return err
		}
		return flowgraph_run.ResumeRunWithOptions(ctx, tx, key, &flowgraph.ResumeFlowgraphRunRequest{
			RunKey:           key,
			EffectDecisions:  decisions,
			ExtraVisits:      extras,
			CaptureDecisions: captures,
		})
	case "clear-paused":
		res, err := flowgraph_run.ClearPausedBranches(ctx, tx, key, flowgraph_run.ClearPausedOptions{
			NodeID:            a.nodeID,
			Key:               a.branchKey,
			DropArrivals:      a.dropArrivals,
			IncludeGatePaused: a.includeGatePaused,
		})
		if err != nil {
			return err
		}
		a.clearResult = res
		return nil
	case "cancel":
		return flowgraph_run.CancelRun(ctx, tx, key)
	}

	// Find the standing run idempotently, or create one ordinary run.
	placement := runPlacement(a.worker, a.workerPeer, sender)
	if a.standing {
		_, err := flowgraph_run.StandingRun(ctx, tx, sender, a.key, a.cluster, placement)
		return err
	}
	return flowgraph_run.StartRun(ctx, tx, sender, key, a.key, a.cluster, placement)
}

// writePreview prints the resume preview for key as protobuf JSON.
func (a *flowgraphRunArgs) writePreview(ctx context.Context, ws world.WorldState, key string) error {
	// Parse explicit simulation choices and compute the read-only preview.
	decisions, extras, captures, err := a.parseResumeChoices()
	if err != nil {
		return err
	}
	resp, err := flowgraph_run.PreviewResume(ctx, ws, &flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey:           key,
		EffectDecisions:  decisions,
		ExtraVisits:      extras,
		CaptureDecisions: captures,
	})
	if err != nil {
		return err
	}

	// Emit protobuf JSON so scripts and humans inspect the exact step actions.
	data, err := resp.MarshalJSON()
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(data, '\n'))
	return err
}

// parsePauseMode converts the CLI --mode flag into a FlowgraphPauseMode.
func parsePauseMode(raw string) (flowgraph.FlowgraphPauseMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "finish", "finish-in-flight":
		return flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT, nil
	case "cancel", "cancel-in-flight":
		return flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT, nil
	default:
		return flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_UNSPECIFIED, errors.Errorf("unknown --mode %q (want finish or cancel)", raw)
	}
}

// parseResumeChoices converts --approve-effect, --keep-paused, --extra-visits,
// --reuse-capture, and --new-capture flags into typed resume maps.
func (a *flowgraphRunArgs) parseResumeChoices() (
	map[string]flowgraph.FlowgraphEffectDecision,
	map[string]uint32,
	map[string]flowgraph.FlowgraphCaptureDecision,
	error,
) {
	// Parse per-Step effect decisions and reject conflicting choices on one Step.
	decisions := make(map[string]flowgraph.FlowgraphEffectDecision)
	for _, id := range a.approveEffects.Value() {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil, nil, errors.New("--approve-effect requires a Step node ID")
		}
		decisions[id] = flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN
	}
	for _, id := range a.keepPaused.Value() {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil, nil, errors.New("--keep-paused requires a Step node ID")
		}
		if decisions[id] == flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN {
			return nil, nil, nil, errors.Errorf("step %q cannot have both --approve-effect and --keep-paused", id)
		}
		decisions[id] = flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED
	}

	// Parse repeatable <node-id>=<count> extra-visit grants.
	extras := make(map[string]uint32, len(a.extraVisits))
	for _, raw := range a.extraVisits {
		nodeID, rawCount, ok := strings.Cut(raw, "=")
		nodeID = strings.TrimSpace(nodeID)
		if !ok || nodeID == "" {
			return nil, nil, nil, errors.Errorf("invalid --extra-visits %q (want <node-id>=<count>)", raw)
		}
		count, err := strconv.ParseUint(strings.TrimSpace(rawCount), 10, 32)
		if err != nil || count == 0 {
			return nil, nil, nil, errors.Errorf("invalid --extra-visits count in %q (want positive uint32)", raw)
		}
		extras[nodeID] = uint32(count)
	}

	// Parse per-capture reuse vs new-capture decisions and reject conflicts on one Step.
	captures := make(map[string]flowgraph.FlowgraphCaptureDecision)
	for _, id := range a.reuseCaptures.Value() {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil, nil, errors.New("--reuse-capture requires a Step node ID")
		}
		captures[id] = flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE
	}
	for _, id := range a.newCaptures.Value() {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil, nil, errors.New("--new-capture requires a Step node ID")
		}
		if captures[id] == flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE {
			return nil, nil, nil, errors.Errorf("step %q cannot have both --reuse-capture and --new-capture", id)
		}
		captures[id] = flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE
	}
	return decisions, extras, captures, nil
}
