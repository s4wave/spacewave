//go:build !js

package spacewave_cli

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
)

// osRunInspectOpts controls how spacewave os inspect selects and renders a build run.
type osRunInspectOpts struct {
	// runID is the explicit build run ID when provided.
	runID string
	// childSpaceID optionally locates the run's disposable sub-Space after restart.
	childSpaceID string
	// jobKey optionally verifies the Forge Job key on reconnect.
	jobKey string
	// latest selects the newest matching run from ListBuildRuns when runID is empty.
	latest bool
	// allowStale permits --latest to select a stale run instead of refusing it.
	allowStale bool
	// showTasks prints the per-task breakdown table.
	showTasks bool
	// showLogs prints task execution logs and failure log tails.
	showLogs bool
	// taskFilter limits task and log output to one named task.
	taskFilter string
	// showArtifacts prints verified artifact tree summaries (and calls InspectArtifactTree).
	showArtifacts bool
	// showEntries prints individual file and symlink entries inside verified artifact trees.
	showEntries bool
	// artifactName selects one artifact tree name for InspectArtifactTree.
	artifactName string
	// stepName selects one step's output tree for InspectArtifactTree.
	stepName string
	// output selects text, json, or yaml formatting.
	output string
}

// newOSRunsCommand builds the spacewave os runs subcommand.
func newOSRunsCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure run listing filters and summary output.
	var phaseFilter string
	var hideStale bool
	return &cli.Command{
		Name:    "runs",
		Aliases: []string{"ls"},
		Usage:   "list persistent OS build runs on the remote OS Host",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "phase",
				Usage:       "filter by run phase (planned, running, verifying, succeeded, failed, canceled, access-denied, worker-lost, stale)",
				Destination: &phaseFilter,
			},
			&cli.BoolFlag{
				Name:        "hide-stale",
				Usage:       "omit runs in RUN_PHASE_STALE or older than the current workspace revision",
				Destination: &hideStale,
			},
		),
		Action: func(c *cli.Context) error {
			// Validate output format and phase filter before contacting the remote host.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			wantPhase, hasPhase, err := parseOSRunPhaseFlag(phaseFilter)
			if err != nil {
				return err
			}

			// Connect to the explicit remote OS Host and list runs.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			runs, workspaceRevs, err := host.listRuns(c.Context, common.workspaceKey)
			if err != nil {
				return err
			}

			// Apply the requested filters before rendering either output format.
			filtered := filterBuildRuns(runs, wantPhase, hasPhase, hideStale, workspaceRevs)
			if outFmt == "json" || outFmt == "yaml" {
				data, err := marshalOSProtoJSON(&os_build_service.ListBuildRunsResponse{Runs: filtered})
				if err != nil {
					return err
				}
				return formatOutput(data, outFmt)
			}
			writeOSRunList(os.Stdout, filtered, workspaceRevs)
			return nil
		},
	}
}

// newOSInspectCommand builds the spacewave os inspect subcommand.
func newOSInspectCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure run selection and deep evidence flags.
	var opts osRunInspectOpts
	return &cli.Command{
		Name:      "inspect",
		Usage:     "inspect a persistent OS build run, its tasks, logs, and verified artifacts",
		ArgsUsage: "[<run-id>]",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "run",
				Usage:       "build run ID to inspect (alternative to positional argument)",
				Destination: &opts.runID,
			},
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &opts.childSpaceID,
			},
			&cli.StringFlag{
				Name:        "job-key",
				Usage:       "Forge Job key for post-restart reconnect verification",
				Destination: &opts.jobKey,
			},
			&cli.BoolFlag{
				Name:        "latest",
				Usage:       "select the newest non-stale run (refuses stale runs unless --allow-stale is set)",
				Destination: &opts.latest,
			},
			&cli.BoolFlag{
				Name:        "allow-stale",
				Usage:       "allow --latest to select a stale run",
				Destination: &opts.allowStale,
			},
			&cli.BoolFlag{
				Name:        "tasks",
				Usage:       "include per-task execution state and cache reuse evidence",
				Destination: &opts.showTasks,
			},
			&cli.BoolFlag{
				Name:        "logs",
				Usage:       "include task logs and failure log tails",
				Destination: &opts.showLogs,
			},
			&cli.StringFlag{
				Name:        "task",
				Usage:       "limit task and log output to one named task",
				Destination: &opts.taskFilter,
			},
			&cli.BoolFlag{
				Name:        "artifacts",
				Usage:       "include verified UnixFS output tree manifests",
				Destination: &opts.showArtifacts,
			},
			&cli.BoolFlag{
				Name:        "entries",
				Usage:       "list individual verified file and symlink entries with SHA-256 digests",
				Destination: &opts.showEntries,
			},
			&cli.StringFlag{
				Name:        "artifact",
				Usage:       "inspect a specific output tree name via InspectArtifactTree",
				Destination: &opts.artifactName,
			},
			&cli.StringFlag{
				Name:        "step",
				Usage:       "inspect a specific step's output tree via InspectArtifactTree",
				Destination: &opts.stepName,
			},
		),
		Action: func(c *cli.Context) error {
			// Resolve and validate run selection flags before contacting the remote host.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			opts.output = outFmt
			if opts.runID == "" && c.NArg() > 0 {
				opts.runID = strings.TrimSpace(c.Args().First())
			}
			if err := validateOSInspectFlags(&opts); err != nil {
				return err
			}

			// Connect to the explicit remote OS Host and load the target run snapshot.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			snap, currentRev, hasCurrentRev, err := resolveRunForInspect(c.Context, host, common.workspaceKey, &opts)
			if err != nil {
				return err
			}

			// Optionally query InspectArtifactTree when artifact evidence is explicitly requested.
			var inspected *os_build_service.InspectArtifactTreeResponse
			if opts.showArtifacts || opts.showEntries || opts.artifactName != "" || opts.stepName != "" {
				inspected, err = fetchOptionalArtifactTree(c.Context, host.build, snap, opts.artifactName, opts.stepName)
				if err != nil {
					return err
				}
			}

			// Emit structured JSON/YAML or the concise human-readable report.
			if outFmt == "json" || outFmt == "yaml" {
				return writeOSInspectStructured(snap, inspected, outFmt)
			}
			writeOSRunInspect(os.Stdout, snap, inspected, currentRev, hasCurrentRev, &opts)
			return nil
		},
	}
}

// newOSWatchCommand builds the spacewave os watch subcommand.
func newOSWatchCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure watch/follow reconnect and log streaming flags.
	var childSpaceID string
	var jobKey string
	var showLogs bool
	return &cli.Command{
		Name:      "watch",
		Aliases:   []string{"follow"},
		Usage:     "watch a persistent OS build run until terminal completion without polling",
		ArgsUsage: "<run-id>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart reconnect",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "job-key",
				Usage:       "Forge Job key for post-restart reconnect verification",
				Destination: &jobKey,
			},
			&cli.BoolFlag{
				Name:        "logs",
				Usage:       "stream new task log lines as they appear",
				Destination: &showLogs,
			},
		),
		Action: func(c *cli.Context) error {
			// Require an explicit run ID and valid output format.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			runID := strings.TrimSpace(c.Args().First())
			if runID == "" {
				return errors.New("os watch requires <run-id>")
			}

			// Connect to the explicit remote OS Host and watch until terminal completion.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			req := &os_build_service.WatchBuildRunRequest{
				RunId:        runID,
				ChildSpaceId: strings.TrimSpace(childSpaceID),
				JobKey:       strings.TrimSpace(jobKey),
			}
			return runOSWatch(c.Context, host.build, req, os.Stdout, outFmt, showLogs)
		},
	}
}

// newOSCancelCommand builds the spacewave os cancel subcommand.
func newOSCancelCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure run cancellation flags.
	var childSpaceID string
	var reason string
	return &cli.Command{
		Name:      "cancel",
		Usage:     "cancel an active or planned OS build run and drain its Forge Tasks",
		ArgsUsage: "<run-id>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "child-space",
				Usage:       "disposable child Space ID for post-restart cancellation",
				Destination: &childSpaceID,
			},
			&cli.StringFlag{
				Name:        "reason",
				Usage:       "optional cancellation reason recorded on the run",
				Destination: &reason,
			},
		),
		Action: func(c *cli.Context) error {
			// Require an explicit run ID and valid output format.
			outFmt, err := validateOSOutputFormat(common.output)
			if err != nil {
				return err
			}
			runID := strings.TrimSpace(c.Args().First())
			if runID == "" {
				return errors.New("os cancel requires <run-id>")
			}

			// Connect to the explicit remote OS Host and cancel the run.
			host, err := connectOSHost(c, common)
			if err != nil {
				return err
			}
			defer host.release()
			resp, err := host.cancelRun(c.Context, &os_build_service.CancelBuildRunRequest{
				RunId:        runID,
				Reason:       strings.TrimSpace(reason),
				ChildSpaceId: strings.TrimSpace(childSpaceID),
			})
			if err != nil {
				return errors.Wrap(err, "cancel OS build run")
			}

			// Emit the post-cancel run snapshot.
			if outFmt == "json" || outFmt == "yaml" {
				data, err := marshalOSProtoJSON(resp)
				if err != nil {
					return err
				}
				return formatOutput(data, outFmt)
			}
			writeOSRunSummary(os.Stdout, resp.GetSnapshot(), 0, false)
			return nil
		},
	}
}

// validateOSInspectFlags checks that inspect flags form a valid selection.
func validateOSInspectFlags(opts *osRunInspectOpts) error {
	// Require either an explicit run ID or --latest, never both ambiguous or neither.
	if opts.runID == "" && !opts.latest {
		return errors.New("os inspect requires <run-id> (or --latest)")
	}
	if opts.runID != "" && opts.latest {
		return errors.New("specify either <run-id> or --latest, not both")
	}
	if opts.allowStale && !opts.latest {
		return errors.New("--allow-stale only applies with --latest")
	}
	return nil
}

// parseOSRunPhaseFlag parses a user-supplied --phase flag into a typed RunPhase.
func parseOSRunPhaseFlag(raw string) (os_build_service.RunPhase, bool, error) {
	// Treat an empty flag as unfiltered.
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return os_build_service.RunPhase_RUN_PHASE_UNKNOWN, false, nil
	}
	clean = strings.TrimPrefix(clean, "run_phase_")
	clean = strings.ReplaceAll(clean, "_", "-")
	switch clean {
	case "planned":
		return os_build_service.RunPhase_RUN_PHASE_PLANNED, true, nil
	case "running":
		return os_build_service.RunPhase_RUN_PHASE_RUNNING, true, nil
	case "verifying":
		return os_build_service.RunPhase_RUN_PHASE_VERIFYING, true, nil
	case "succeeded":
		return os_build_service.RunPhase_RUN_PHASE_SUCCEEDED, true, nil
	case "failed":
		return os_build_service.RunPhase_RUN_PHASE_FAILED, true, nil
	case "canceled", "cancelled":
		return os_build_service.RunPhase_RUN_PHASE_CANCELED, true, nil
	case "access-denied":
		return os_build_service.RunPhase_RUN_PHASE_ACCESS_DENIED, true, nil
	case "worker-lost":
		return os_build_service.RunPhase_RUN_PHASE_WORKER_LOST, true, nil
	case "stale":
		return os_build_service.RunPhase_RUN_PHASE_STALE, true, nil
	default:
		return os_build_service.RunPhase_RUN_PHASE_UNKNOWN, false, errors.Errorf("unknown --phase %q", raw)
	}
}

// isOSRunTerminal reports whether phase is a terminal BuildRunSnapshot phase.
func isOSRunTerminal(phase os_build_service.RunPhase) bool {
	switch phase {
	case os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
		os_build_service.RunPhase_RUN_PHASE_FAILED,
		os_build_service.RunPhase_RUN_PHASE_CANCELED,
		os_build_service.RunPhase_RUN_PHASE_ACCESS_DENIED,
		os_build_service.RunPhase_RUN_PHASE_WORKER_LOST,
		os_build_service.RunPhase_RUN_PHASE_STALE:
		return true
	default:
		return false
	}
}

// isOSRunStale reports whether snap is in RUN_PHASE_STALE or older than currentWorkspaceRev.
func isOSRunStale(snap *os_build_service.BuildRunSnapshot, currentWorkspaceRev uint64, hasCurrentRev bool) bool {
	if snap == nil {
		return false
	}
	if snap.GetPhase() == os_build_service.RunPhase_RUN_PHASE_STALE {
		return true
	}
	if hasCurrentRev && currentWorkspaceRev > 0 && snap.GetWorkspaceRevision() > 0 && snap.GetWorkspaceRevision() < currentWorkspaceRev {
		return true
	}
	return false
}

// selectBuildRunFromList chooses a run from ListBuildRuns results with stale-run fencing.
func selectBuildRunFromList(
	runs []*os_build_service.BuildRunSnapshot,
	runID string,
	latest bool,
	allowStale bool,
	workspaceRevs map[string]uint64,
) (*os_build_service.BuildRunSnapshot, error) {
	// Match an explicit run ID first without refusing stale runs.
	cleanID := strings.TrimSpace(runID)
	if cleanID != "" {
		for _, r := range runs {
			if r.GetRunId() == cleanID {
				return r, nil
			}
		}
		return nil, errors.Errorf("build run %q not found", cleanID)
	}

	// Refuse implicit selection unless --latest was explicitly requested.
	if !latest {
		return nil, errors.New("build run ID is required (or pass --latest)")
	}
	if len(runs) == 0 {
		return nil, errors.New("no OS build runs found")
	}

	// Check whether the newest run is stale and refuse unless --allow-stale is set.
	newest := runs[0]
	curRev, hasCur := workspaceRevs[newest.GetWorkspaceKey()]
	if isOSRunStale(newest, curRev, hasCur) && !allowStale {
		if newest.GetPhase() == os_build_service.RunPhase_RUN_PHASE_STALE {
			return nil, errors.Errorf(
				"latest build run %q is stale (RUN_PHASE_STALE); pass the explicit run ID or --allow-stale to inspect it",
				newest.GetRunId(),
			)
		}
		return nil, errors.Errorf(
			"latest build run %q is stale (planned workspace rev %d < current rev %d for %s); pass the explicit run ID or --allow-stale to inspect it",
			newest.GetRunId(),
			newest.GetWorkspaceRevision(),
			curRev,
			newest.GetWorkspaceKey(),
		)
	}
	return newest, nil
}

// resolveRunForInspect loads the target BuildRunSnapshot from the remote OS Host.
func resolveRunForInspect(
	ctx context.Context,
	host *osHostConnection,
	workspaceKey string,
	opts *osRunInspectOpts,
) (*os_build_service.BuildRunSnapshot, uint64, bool, error) {
	// Reconnect directly via WatchBuildRun when --child-space or --job-key is supplied.
	if opts.runID != "" && (opts.childSpaceID != "" || opts.jobKey != "") {
		snap, err := fetchSingleRunSnapshot(ctx, host.build, &os_build_service.WatchBuildRunRequest{
			RunId:        opts.runID,
			ChildSpaceId: strings.TrimSpace(opts.childSpaceID),
			JobKey:       strings.TrimSpace(opts.jobKey),
		})
		if err != nil {
			return nil, 0, false, err
		}
		curRev, hasCur, _ := lookupWorkspaceRevision(ctx, host.mount.Engine, snap.GetWorkspaceKey())
		return snap, curRev, hasCur, nil
	}

	// List known runs and select the matching or latest run with stale-run fencing.
	runs, workspaceRevs, err := host.listRuns(ctx, workspaceKey)
	if err != nil {
		return nil, 0, false, err
	}
	snap, err := selectBuildRunFromList(runs, opts.runID, opts.latest, opts.allowStale, workspaceRevs)
	if err != nil {
		// Fall back to a direct reconnect probe when an explicit run ID is not in memory.
		if opts.runID != "" {
			directSnap, directErr := fetchSingleRunSnapshot(ctx, host.build, &os_build_service.WatchBuildRunRequest{
				RunId: opts.runID,
			})
			if directErr == nil {
				curRev, hasCur, _ := lookupWorkspaceRevision(ctx, host.mount.Engine, directSnap.GetWorkspaceKey())
				return directSnap, curRev, hasCur, nil
			}
		}
		return nil, 0, false, err
	}
	curRev, hasCur := workspaceRevs[snap.GetWorkspaceKey()]
	return snap, curRev, hasCur, nil
}

// fetchSingleRunSnapshot reads the initial BuildRunSnapshot from WatchBuildRun and closes the stream.
func fetchSingleRunSnapshot(
	ctx context.Context,
	buildSvc os_build_service.SRPCOSBuildServiceClient,
	req *os_build_service.WatchBuildRunRequest,
) (*os_build_service.BuildRunSnapshot, error) {
	// Cancel the watch context after receiving the first snapshot so no stream leaks.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := buildSvc.WatchBuildRun(watchCtx, req)
	if err != nil {
		return nil, errors.Wrap(err, "watch OS build run")
	}
	defer stream.Close()
	snap, err := stream.Recv()
	if err != nil {
		return nil, errors.Wrap(err, "receive OS build run snapshot")
	}
	return snap, nil
}

// fetchOptionalArtifactTree queries InspectArtifactTree for a run when artifact details are requested.
func fetchOptionalArtifactTree(
	ctx context.Context,
	buildSvc os_build_service.SRPCOSBuildServiceClient,
	snap *os_build_service.BuildRunSnapshot,
	artifactName, stepName string,
) (*os_build_service.InspectArtifactTreeResponse, error) {
	// Only call InspectArtifactTree when an explicit artifact/step was asked for or outputs are verified.
	if !snap.GetOutputsVerified() && artifactName == "" && stepName == "" {
		return nil, nil
	}
	resp, err := buildSvc.InspectArtifactTree(ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        snap.GetRunId(),
		ChildSpaceId: snap.GetChildSpaceId(),
		ArtifactName: strings.TrimSpace(artifactName),
		StepName:     strings.TrimSpace(stepName),
	})
	if err != nil {
		return nil, errors.Wrap(err, "inspect artifact tree")
	}
	return resp, nil
}

// runOSWatch streams WatchBuildRun updates until terminal completion and verifies terminal truth.
func runOSWatch(
	ctx context.Context,
	buildSvc os_build_service.SRPCOSBuildServiceClient,
	req *os_build_service.WatchBuildRunRequest,
	w io.Writer,
	outFmt string,
	showLogs bool,
) error {
	// Open the WatchBuildRun stream without polling.
	stream, err := buildSvc.WatchBuildRun(ctx, req)
	if err != nil {
		return errors.Wrap(err, "watch OS build run")
	}
	defer stream.Close()

	// Consume snapshots until a terminal phase arrives or the stream closes.
	var lastSnap *os_build_service.BuildRunSnapshot
	var lastKey string
	seenLogs := make(map[string]int)
	for {
		snap, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return errors.Wrap(err, "watch OS build run stream")
		}
		lastSnap = snap
		if outFmt == "text" {
			key := buildRunProgressKey(snap)
			if key != lastKey {
				io.WriteString(w, formatOSRunProgressLine(snap)+"\n")
				lastKey = key
			}
			if showLogs {
				writeNewOSTaskLogs(w, snap.GetTasks(), seenLogs)
			}
		}
		if isOSRunTerminal(snap.GetPhase()) {
			break
		}
	}

	// Refuse empty streams and non-terminal EOF so watch never invents success.
	if lastSnap == nil {
		return errors.New("watch stream closed without any build run snapshot")
	}
	if outFmt == "json" || outFmt == "yaml" {
		data, err := marshalOSProtoJSON(lastSnap)
		if err != nil {
			return err
		}
		if err := formatOutput(data, outFmt); err != nil {
			return err
		}
	} else {
		io.WriteString(w, "\n")
		writeOSRunSummary(w, lastSnap, 0, false)
	}
	return verifyTerminalRunOutcome(lastSnap)
}

// verifyTerminalRunOutcome enforces terminal-truth exit semantics for a watched build run.
func verifyTerminalRunOutcome(snap *os_build_service.BuildRunSnapshot) error {
	// Never treat a non-terminal snapshot as success.
	if snap == nil {
		return errors.New("build run snapshot is empty")
	}
	if !isOSRunTerminal(snap.GetPhase()) {
		return errors.Errorf("build run %q ended before reaching a terminal phase (last phase: %s)", snap.GetRunId(), formatOSRunPhase(snap.GetPhase()))
	}

	// Require verified outputs and typed Succeeded outcome for RUN_PHASE_SUCCEEDED.
	if snap.GetPhase() == os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		if !snap.GetOutputsVerified() {
			return errors.Errorf("build run %q reported SUCCEEDED without outputs_verified=true", snap.GetRunId())
		}
		if snap.GetSucceeded() == nil {
			return errors.Errorf("build run %q reported SUCCEEDED without verified terminal outcome evidence", snap.GetRunId())
		}
		return nil
	}

	// Return a specific terminal error describing why the run did not succeed.
	return errors.New(formatOSRunTerminalError(snap))
}

// formatOSRunTerminalError builds a concise error message for any non-succeeded terminal run.
func formatOSRunTerminalError(snap *os_build_service.BuildRunSnapshot) string {
	// Prefer the typed outcome detail when present.
	runID := snap.GetRunId()
	phase := formatOSRunPhase(snap.GetPhase())
	switch out := snap.GetOutcome().(type) {
	case *os_build_service.BuildRunSnapshot_Failed:
		detail := strings.TrimSpace(out.Failed.GetReason())
		if task := strings.TrimSpace(out.Failed.GetFailedTaskName()); task != "" {
			detail = "task " + task + ": " + detail
		}
		return "build run " + runID + " failed: " + fallbackString(detail, snap.GetFailureReason(), "unknown failure")
	case *os_build_service.BuildRunSnapshot_Canceled:
		return "build run " + runID + " canceled: " + fallbackString(out.Canceled.GetReason(), snap.GetFailureReason(), "canceled")
	case *os_build_service.BuildRunSnapshot_AccessDenied:
		subj := strings.TrimSpace(out.AccessDenied.GetDeniedSubject())
		reason := fallbackString(out.AccessDenied.GetReason(), snap.GetFailureReason(), "access denied")
		if subj != "" {
			return "build run " + runID + " access denied (" + subj + "): " + reason
		}
		return "build run " + runID + " access denied: " + reason
	case *os_build_service.BuildRunSnapshot_WorkerLost:
		return "build run " + runID + " worker lost (" + out.WorkerLost.GetDeviceKey() + "): " +
			fallbackString(out.WorkerLost.GetReason(), snap.GetFailureReason(), "worker disconnected")
	case *os_build_service.BuildRunSnapshot_Stale:
		return "build run " + runID + " stale (planned rev " + strconv.FormatUint(out.Stale.GetPlannedRevision(), 10) +
			" != current rev " + strconv.FormatUint(out.Stale.GetCurrentRevision(), 10) + "): " +
			fallbackString(out.Stale.GetReason(), snap.GetFailureReason(), "workspace changed")
	default:
		return "build run " + runID + " ended in " + phase + ": " + fallbackString(snap.GetFailureReason(), "did not succeed")
	}
}

// readRunWorkspaceRevisions reads the current draft_revision for each unique workspace in runs.
func readRunWorkspaceRevisions(ctx context.Context, host *osHostConnection, runs []*os_build_service.BuildRunSnapshot) map[string]uint64 {
	// Look up each distinct workspace key at most once.
	revs := make(map[string]uint64)
	if host == nil || host.mount == nil || host.mount.Engine == nil {
		return revs
	}
	for _, r := range runs {
		wk := strings.TrimSpace(r.GetWorkspaceKey())
		if wk == "" {
			continue
		}
		if _, seen := revs[wk]; seen {
			continue
		}
		if rev, ok, err := lookupWorkspaceRevision(ctx, host.mount.Engine, wk); err == nil && ok {
			revs[wk] = rev
		}
	}
	return revs
}

// filterBuildRuns applies optional phase and staleness filters to runs.
func filterBuildRuns(
	runs []*os_build_service.BuildRunSnapshot,
	wantPhase os_build_service.RunPhase,
	hasPhase bool,
	hideStale bool,
	workspaceRevs map[string]uint64,
) []*os_build_service.BuildRunSnapshot {
	// Retain runs matching every active filter while preserving newest-first ordering.
	out := make([]*os_build_service.BuildRunSnapshot, 0, len(runs))
	for _, r := range runs {
		if hasPhase && r.GetPhase() != wantPhase {
			continue
		}
		curRev, hasCur := workspaceRevs[r.GetWorkspaceKey()]
		if hideStale && isOSRunStale(r, curRev, hasCur) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// writeOSRunList renders a concise table of persistent build runs.
func writeOSRunList(w io.Writer, runs []*os_build_service.BuildRunSnapshot, workspaceRevs map[string]uint64) {
	// Handle the empty list cleanly.
	if len(runs) == 0 {
		io.WriteString(w, "No OS build runs found.\n")
		return
	}

	// Build summary rows with explicit staleness and verification indicators.
	rows := [][]string{{"RUN", "PHASE", "VERIFIED", "MODE", "WORKSPACE", "DEVICE", "UPDATED"}}
	for _, r := range runs {
		curRev, hasCur := workspaceRevs[r.GetWorkspaceKey()]
		phase := formatOSRunPhase(r.GetPhase())
		if r.GetPhase() != os_build_service.RunPhase_RUN_PHASE_STALE && isOSRunStale(r, curRev, hasCur) {
			phase += " (stale)"
		}
		verified := "no"
		if r.GetOutputsVerified() {
			verified = "yes"
		}
		wsLabel := r.GetWorkspaceKey()
		if rev := r.GetWorkspaceRevision(); rev > 0 {
			wsLabel += "@r" + strconv.FormatUint(rev, 10)
		}
		rows = append(rows, []string{
			r.GetRunId(),
			phase,
			verified,
			formatOSBuildMode(r.GetMode()),
			wsLabel,
			r.GetDeviceKey(),
			formatOSTimestamp(r.GetUpdatedAt()),
		})
	}
	writeTable(w, "", rows)
}

// writeOSRunSummary renders the default concise summary of one BuildRunSnapshot.
func writeOSRunSummary(w io.Writer, snap *os_build_service.BuildRunSnapshot, currentRev uint64, hasCurrentRev bool) {
	// Format key run metadata and terminal evidence fields.
	phase := formatOSRunPhase(snap.GetPhase())
	if snap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_STALE && isOSRunStale(snap, currentRev, hasCurrentRev) {
		phase += " (stale: workspace at rev " + strconv.FormatUint(currentRev, 10) + ")"
	}
	verified := "no"
	if snap.GetOutputsVerified() {
		verified = "yes"
	}
	pairs := [][2]string{
		{"Run", snap.GetRunId()},
		{"Phase", phase},
		{"Outputs verified", verified},
		{"Mode", formatOSBuildMode(snap.GetMode())},
		{"Workspace", snap.GetWorkspaceKey() + " (rev " + strconv.FormatUint(snap.GetWorkspaceRevision(), 10) + ")"},
		{"Device", snap.GetDeviceKey()},
	}

	// Include placement and digests only when reported by the host.
	if wk := strings.TrimSpace(snap.GetWorkerKey()); wk != "" {
		pairs = append(pairs, [2]string{"Worker", wk})
	}
	if cs := strings.TrimSpace(snap.GetChildSpaceId()); cs != "" {
		pairs = append(pairs, [2]string{"Child Space", cs})
	}
	if pd := strings.TrimSpace(snap.GetPlanDigest()); pd != "" {
		pairs = append(pairs, [2]string{"Plan digest", truncateID(pd, 20)})
	}
	if id := strings.TrimSpace(snap.GetInputDigest()); id != "" {
		pairs = append(pairs, [2]string{"Input digest", truncateID(id, 20)})
	}
	pairs = append(pairs, [2]string{"Tasks", formatOSTaskCounts(snap)})
	if len(snap.GetArtifacts()) > 0 {
		pairs = append(pairs, [2]string{"Artifacts", strconv.Itoa(len(snap.GetArtifacts())) + " verified tree(s)"})
	}
	if ts := formatOSTimestamp(snap.GetUpdatedAt()); ts != "-" {
		pairs = append(pairs, [2]string{"Updated", ts})
	}

	// Include typed outcome details when present.
	switch out := snap.GetOutcome().(type) {
	case *os_build_service.BuildRunSnapshot_Succeeded:
		pairs = append(pairs,
			[2]string{"Primary output", out.Succeeded.GetPrimaryOutputStep() + "/" + out.Succeeded.GetPrimaryOutputTree()},
			[2]string{"Manifest digest", truncateID(out.Succeeded.GetPrimaryManifestDigest(), 20)},
		)
		if len(out.Succeeded.GetPromotedTargets()) > 0 {
			pairs = append(pairs, [2]string{"Promoted", strings.Join(out.Succeeded.GetPromotedTargets(), ", ")})
		}
	case *os_build_service.BuildRunSnapshot_Failed:
		if task := strings.TrimSpace(out.Failed.GetFailedTaskName()); task != "" {
			pairs = append(pairs, [2]string{"Failed task", task})
		}
		pairs = append(pairs, [2]string{"Failure", fallbackString(out.Failed.GetReason(), snap.GetFailureReason(), "failed")})
	case *os_build_service.BuildRunSnapshot_Canceled:
		pairs = append(pairs, [2]string{"Canceled", fallbackString(out.Canceled.GetReason(), snap.GetFailureReason(), "canceled")})
	case *os_build_service.BuildRunSnapshot_AccessDenied:
		pairs = append(pairs, [2]string{"Access denied", fallbackString(out.AccessDenied.GetReason(), snap.GetFailureReason(), "denied")})
	case *os_build_service.BuildRunSnapshot_WorkerLost:
		pairs = append(pairs, [2]string{"Worker lost", fallbackString(out.WorkerLost.GetReason(), snap.GetFailureReason(), "worker lost")})
	case *os_build_service.BuildRunSnapshot_Stale:
		pairs = append(pairs,
			[2]string{"Stale reason", fallbackString(out.Stale.GetReason(), snap.GetFailureReason(), "workspace changed")},
			[2]string{"Revisions", "planned " + strconv.FormatUint(out.Stale.GetPlannedRevision(), 10) + " vs current " +
				strconv.FormatUint(out.Stale.GetCurrentRevision(), 10)},
		)
	default:
		if reason := strings.TrimSpace(snap.GetFailureReason()); reason != "" {
			pairs = append(pairs, [2]string{"Detail", reason})
		}
	}
	writeFields(w, pairs)
}

// writeOSRunInspect prints the summary and any requested deeper task, log, and artifact evidence.
func writeOSRunInspect(
	w io.Writer,
	snap *os_build_service.BuildRunSnapshot,
	inspected *os_build_service.InspectArtifactTreeResponse,
	currentRev uint64,
	hasCurrentRev bool,
	opts *osRunInspectOpts,
) {
	// Always lead with the concise summary.
	writeOSRunSummary(w, snap, currentRev, hasCurrentRev)

	// Print per-task state when --tasks or --task is requested.
	if opts.showTasks || opts.taskFilter != "" {
		io.WriteString(w, "\nTasks:\n")
		writeOSTaskTable(w, snap, opts.taskFilter)
	}

	// Print task logs or failure log tail when --logs is requested.
	if opts.showLogs {
		io.WriteString(w, "\nLogs:\n")
		writeOSTaskLogSection(w, snap, opts.taskFilter)
	}

	// Print verified artifact manifests and optional entries when requested.
	if opts.showArtifacts || opts.showEntries || opts.artifactName != "" || opts.stepName != "" {
		io.WriteString(w, "\nArtifacts:\n")
		writeOSArtifactSection(w, snap, inspected, opts.showEntries)
	}
}

// writeOSTaskTable prints the per-task execution breakdown.
func writeOSTaskTable(w io.Writer, snap *os_build_service.BuildRunSnapshot, taskFilter string) {
	// Filter tasks by name when --task is set.
	tasks := snap.GetTasks()
	rows := [][]string{{"TASK", "KIND", "STATE", "PASSES", "CACHE", "OUTPUTS", "ERROR"}}
	filter := strings.TrimSpace(taskFilter)
	for _, t := range tasks {
		if filter != "" && t.GetName() != filter {
			continue
		}
		cacheCol := "-"
		if c := strings.TrimSpace(t.GetCachedFromTask()); c != "" {
			cacheCol = "hit:" + truncateID(c, 16)
		}
		outNames := make([]string, 0, len(t.GetOutputs()))
		for _, o := range t.GetOutputs() {
			outNames = append(outNames, o.GetName())
		}
		rows = append(rows, []string{
			t.GetName(),
			t.GetKind(),
			osTaskOutcome(snap, t),
			strconv.FormatUint(uint64(t.GetPassCount()), 10),
			cacheCol,
			fallbackString(strings.Join(outNames, ","), "-"),
			fallbackString(t.GetFailError(), "-"),
		})
	}
	if len(rows) == 1 {
		io.WriteString(w, "  (no matching tasks)\n")
		return
	}
	writeTable(w, "  ", rows)
}

// writeOSTaskLogSection prints task execution logs and any failed-run log tail.
func writeOSTaskLogSection(w io.Writer, snap *os_build_service.BuildRunSnapshot, taskFilter string) {
	// Emit matching task logs in Plan order.
	filter := strings.TrimSpace(taskFilter)
	printed := false
	for _, t := range snap.GetTasks() {
		if filter != "" && t.GetName() != filter {
			continue
		}
		if len(t.GetLogs()) == 0 {
			continue
		}
		printed = true
		io.WriteString(w, "  ["+t.GetName()+"]\n")
		for _, line := range t.GetLogs() {
			io.WriteString(w, "    "+line+"\n")
		}
	}

	// Fall back to RunOutcomeFailed.LogTail when per-task logs are absent.
	if !printed && filter == "" {
		if failed := snap.GetFailed(); failed != nil && len(failed.GetLogTail()) > 0 {
			printed = true
			for _, line := range failed.GetLogTail() {
				io.WriteString(w, "  "+line+"\n")
			}
		}
	}
	if !printed {
		io.WriteString(w, "  (no logs recorded)\n")
	}
}

// writeOSArtifactSection renders verified artifact manifests and optional file entries.
func writeOSArtifactSection(
	w io.Writer,
	snap *os_build_service.BuildRunSnapshot,
	inspected *os_build_service.InspectArtifactTreeResponse,
	showEntries bool,
) {
	// Collect manifests from the live InspectArtifactTree response or snapshot.
	var manifests []*os_build_service.ArtifactTreeManifest
	if inspected.GetManifest().GetRootRef() != "" {
		manifests = []*os_build_service.ArtifactTreeManifest{inspected.GetManifest()}
	} else {
		manifests = snap.GetArtifacts()
	}
	if len(manifests) == 0 {
		io.WriteString(w, "  (no verified artifact trees)\n")
		return
	}

	// Print manifest summary rows.
	rows := [][]string{{"NAME", "ENTRIES", "BYTES", "DIGEST", "ROOT REF"}}
	for _, m := range manifests {
		rows = append(rows, []string{
			m.GetName(),
			strconv.FormatUint(uint64(m.GetEntryCount()), 10),
			strconv.FormatInt(m.GetTotalBytes(), 10),
			truncateID(m.GetDigest(), 20),
			truncateID(m.GetRootRef(), 24),
		})
	}
	writeTable(w, "  ", rows)

	// Print individual verified file and symlink entries when --entries is set.
	if !showEntries {
		return
	}
	for _, m := range manifests {
		io.WriteString(w, "\n  Entries for "+m.GetName()+":\n")
		entryRows := [][]string{{"PATH", "SIZE", "MODE", "SHA256 / TARGET"}}
		for _, e := range m.GetEntries() {
			detail := e.GetSha256()
			if target := strings.TrimSpace(e.GetSymlinkTarget()); target != "" {
				detail = "-> " + target
			}
			entryRows = append(entryRows, []string{
				e.GetPath(),
				strconv.FormatInt(e.GetSize(), 10),
				"0" + strconv.FormatUint(uint64(e.GetMode()), 8),
				detail,
			})
		}
		writeTable(w, "    ", entryRows)
	}
}

// writeOSInspectStructured emits JSON or YAML for spacewave os inspect.
func writeOSInspectStructured(
	snap *os_build_service.BuildRunSnapshot,
	inspected *os_build_service.InspectArtifactTreeResponse,
	outFmt string,
) error {
	// When InspectArtifactTree was queried, emit it directly; otherwise emit the run snapshot.
	var data []byte
	var err error
	if inspected != nil {
		data, err = marshalOSProtoJSON(inspected)
	} else {
		data, err = marshalOSProtoJSON(snap)
	}
	if err != nil {
		return err
	}
	return formatOutput(data, outFmt)
}

// marshalOSProtoJSON marshals a protobuf-go-lite message to JSON bytes.
func marshalOSProtoJSON(msg interface{ MarshalJSON() ([]byte, error) }) ([]byte, error) {
	// Use the generated protobuf-go-lite JSON marshaler without encoding/json.
	data, err := msg.MarshalJSON()
	if err != nil {
		return nil, errors.Wrap(err, "marshal protobuf json")
	}
	return data, nil
}

// buildRunProgressKey produces a deduplication key for streaming watch updates.
func buildRunProgressKey(snap *os_build_service.BuildRunSnapshot) string {
	// Track phase, verified flag, and per-task states so unchanged snapshots do not spam output.
	var b strings.Builder
	b.WriteString(snap.GetPhase().String())
	b.WriteByte('|')
	if snap.GetOutputsVerified() {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	for _, t := range snap.GetTasks() {
		b.WriteByte('|')
		b.WriteString(t.GetName())
		b.WriteByte('=')
		b.WriteString(t.GetState())
	}
	return b.String()
}

// formatOSRunProgressLine formats a single concise transition line for watch output.
func formatOSRunProgressLine(snap *os_build_service.BuildRunSnapshot) string {
	// Summarize phase, task counts, and verified status on one line.
	line := "[" + formatOSTimestamp(snap.GetUpdatedAt()) + "] " +
		snap.GetRunId() + " " + formatOSRunPhase(snap.GetPhase()) +
		" (" + formatOSTaskCounts(snap) + ")"
	if snap.GetOutputsVerified() {
		line += " verified"
	}
	return line
}

// writeNewOSTaskLogs prints only newly observed log lines per task during watch.
func writeNewOSTaskLogs(w io.Writer, tasks []*os_build_service.BuildTaskSnapshot, seen map[string]int) {
	// Track the last printed log index per task name.
	for _, t := range tasks {
		logs := t.GetLogs()
		start := seen[t.GetName()]
		if start >= len(logs) {
			continue
		}
		for _, line := range logs[start:] {
			io.WriteString(w, "  ["+t.GetName()+"] "+line+"\n")
		}
		seen[t.GetName()] = len(logs)
	}
}

// osTaskOutcome distinguishes Forge terminal flags from successful work.
// Cancellation can freeze a snapshot before running passes acknowledge it.
func osTaskOutcome(snap *os_build_service.BuildRunSnapshot, t *os_build_service.BuildTaskSnapshot) string {
	switch {
	case t.GetCanceled():
		return "canceled"
	case t.GetFailed():
		return "failed"
	case t.GetComplete():
		return "done"
	case snap.GetPhase() == os_build_service.RunPhase_RUN_PHASE_CANCELED:
		return "unfinished at cancellation"
	default:
		return t.GetState()
	}
}

// formatOSTaskCounts counts successful work separately from other outcomes.
func formatOSTaskCounts(snap *os_build_service.BuildRunSnapshot) string {
	// Count terminal outcomes once, including canceled tasks marked complete.
	tasks := snap.GetTasks()
	var complete, failed, cached, canceled, unfinished int
	for _, t := range tasks {
		switch osTaskOutcome(snap, t) {
		case "done":
			complete++
			if strings.TrimSpace(t.GetCachedFromTask()) != "" {
				cached++
			}
		case "failed":
			failed++
		case "canceled":
			canceled++
		case "unfinished at cancellation":
			unfinished++
		}
	}

	// Keep successful work first, with cached results as a subset.
	summary := strconv.Itoa(complete) + "/" + strconv.Itoa(len(tasks)) + " complete"
	if cached > 0 {
		summary += ", " + strconv.Itoa(cached) + " cached"
	}
	if failed > 0 {
		summary += ", " + strconv.Itoa(failed) + " failed"
	}
	if canceled > 0 {
		summary += ", " + strconv.Itoa(canceled) + " canceled"
	}
	if unfinished > 0 {
		summary += ", " + strconv.Itoa(unfinished) + " unfinished at cancellation"
	}
	return summary
}

// formatOSRunPhase formats a RunPhase enum in concise lowercase user-facing text.
func formatOSRunPhase(phase os_build_service.RunPhase) string {
	switch phase {
	case os_build_service.RunPhase_RUN_PHASE_PLANNED:
		return "planned"
	case os_build_service.RunPhase_RUN_PHASE_RUNNING:
		return "running"
	case os_build_service.RunPhase_RUN_PHASE_VERIFYING:
		return "verifying"
	case os_build_service.RunPhase_RUN_PHASE_SUCCEEDED:
		return "succeeded"
	case os_build_service.RunPhase_RUN_PHASE_FAILED:
		return "failed"
	case os_build_service.RunPhase_RUN_PHASE_CANCELED:
		return "canceled"
	case os_build_service.RunPhase_RUN_PHASE_ACCESS_DENIED:
		return "access-denied"
	case os_build_service.RunPhase_RUN_PHASE_WORKER_LOST:
		return "worker-lost"
	case os_build_service.RunPhase_RUN_PHASE_STALE:
		return "stale"
	default:
		return "unknown"
	}
}

// formatOSBuildMode formats a BuildMode enum concisely.
func formatOSBuildMode(mode os_build_service.BuildMode) string {
	switch mode {
	case os_build_service.BuildMode_BUILD_MODE_WHOLE:
		return "whole"
	case os_build_service.BuildMode_BUILD_MODE_GRAPH:
		return "graph"
	default:
		return "unknown"
	}
}

// formatOSTimestamp formats a protobuf timestamp in UTC RFC3339 or "-" when unset.
func formatOSTimestamp(ts interface {
	AsTime() time.Time
	SizeVT() int
}) string {
	if ts == nil || ts.SizeVT() == 0 {
		return "-"
	}
	t := ts.AsTime()
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// fallbackString returns the first non-empty trimmed string in values.
func fallbackString(values ...string) string {
	for _, v := range values {
		if clean := strings.TrimSpace(v); clean != "" {
			return clean
		}
	}
	return ""
}

// listRuns pairs the selected host's snapshots with current saved revisions.
func (h *osHostConnection) listRuns(ctx context.Context, workspaceKey string) ([]*os_build_service.BuildRunSnapshot, map[string]uint64, error) {
	// Read each workspace revision once, even when many runs use it.
	resp, err := h.build.ListBuildRuns(ctx, &os_build_service.ListBuildRunsRequest{WorkspaceKey: strings.TrimSpace(workspaceKey)})
	if err != nil {
		return nil, nil, errors.Wrap(err, "list OS build runs")
	}
	return resp.GetRuns(), readRunWorkspaceRevisions(ctx, h, resp.GetRuns()), nil
}

// cancelRun checks the receipt against the selected run before displaying it.
func (h *osHostConnection) cancelRun(ctx context.Context, req *os_build_service.CancelBuildRunRequest) (*os_build_service.CancelBuildRunResponse, error) {
	// A child identifier, when provided, must survive the round trip.
	resp, err := h.build.CancelBuildRun(ctx, req)
	if err != nil {
		return nil, err
	}
	snap := resp.GetSnapshot()
	if snap.GetRunId() != req.GetRunId() || (req.GetChildSpaceId() != "" && snap.GetChildSpaceId() != req.GetChildSpaceId()) {
		return nil, errors.New("unexpected OS cancellation receipt")
	}
	return resp, nil
}
