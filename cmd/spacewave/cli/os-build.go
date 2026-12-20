//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	svc "github.com/s4wave/spacewave/os/build/service"
	workspace "github.com/s4wave/spacewave/os/workspace"
)

// newOSBuildCommand freezes one workspace revision. Only build submits it.
func newOSBuildCommand(submit bool) *cli.Command {
	// Share mode and workspace flags, reserving detach for submission.
	var a osCommonArgs
	var mode string
	var detach bool
	flags := buildOSCommonFlags(&a, true, true)
	flags = append(flags, &cli.StringFlag{Name: "mode", Usage: "graph for package tasks, whole for one build", Value: "graph", Destination: &mode})
	name, usage := "plan", "preview a saved workspace and its frozen Forge plan"
	if submit {
		name, usage = "build", "build a saved OS workspace and follow it to verified outputs"
		flags = append(flags, &cli.BoolFlag{Name: "detach", Usage: "return the run ID after submission", Destination: &detach})
	}
	return &cli.Command{Name: name, Usage: usage, Flags: flags, Action: func(c *cli.Context) error {
		// Validate before allocating the child Space.
		if c.NArg() != 0 {
			return errors.New("choose the saved workspace with --workspace")
		}
		format, err := validateOSOutputFormat(a.output)
		if err != nil {
			return err
		}
		var m svc.BuildMode
		switch mode {
		case "graph":
			m = svc.BuildMode_BUILD_MODE_GRAPH
		case "whole":
			m = svc.BuildMode_BUILD_MODE_WHOLE
		default:
			return errors.New("--mode must be graph or whole")
		}

		// Resolve the Device and read the saved workspace revision.
		h, err := connectOSHost(c, &a)
		if err != nil {
			return err
		}
		defer h.release()
		key, rev, err := h.savedWorkspace(c.Context, a.workspaceKey)
		if err != nil {
			return err
		}

		// Keep the frozen plan and submission on the selected connection.
		snap, err := h.prepareBuild(c.Context, key, rev, m, submit)
		if err != nil {
			return err
		}

		// Follow the submitted run unless the caller requested a receipt.
		if submit {
			if !detach {
				if format == "text" {
					writeOSRunSummary(os.Stdout, snap, rev, true)
				}
				return runOSWatch(c.Context, h.build, &svc.WatchBuildRunRequest{RunId: snap.GetRunId(), ChildSpaceId: snap.GetChildSpaceId()}, os.Stdout, format, false)
			}
		}

		// Print a plan or a detached receipt without claiming completion.
		if format == "text" {
			writeOSRunSummary(os.Stdout, snap, rev, true)
			return nil
		}
		data, err := marshalOSProtoJSON(snap)
		if err != nil {
			return err
		}
		return formatOutput(data, format)
	}}
}

// savedWorkspace selects the sole workspace only when the caller omitted its key.
func (h *osHostConnection) savedWorkspace(ctx context.Context, key string) (string, uint64, error) {
	// Resolve a blank selector without guessing between workspaces.
	key = strings.TrimSpace(key)
	if key == "" {
		// Two results are enough to detect ambiguity without scanning a fleet.
		err := world.ExecTransaction(ctx, h.mount.Engine, false, func(ctx context.Context, w world.WorldState) error {
			// Read just the first two typed keys.
			keys, more, err := w.ListObjectsWithType(ctx, workspace.SkiffOSWorkspaceTypeID, "", 2)
			if err != nil {
				return err
			}
			if len(keys) == 0 {
				return errors.New("no saved OS workspace in this Space")
			}
			if len(keys) != 1 || more {
				return errors.New("more than one OS workspace, choose one with --workspace")
			}
			key = keys[0]
			return nil
		})
		if err != nil {
			return "", 0, err
		}
	}

	// Fence the plan to a committed revision.
	rev, found, err := lookupWorkspaceRevision(ctx, h.mount.Engine, key)
	if err != nil {
		return "", 0, err
	}
	if !found || rev == 0 {
		return "", 0, errors.Errorf("workspace %q has no saved revision", key)
	}
	return key, rev, nil
}

// checkedOSStart fences submission to the chosen Device, inputs and frozen plan.
func checkedOSStart(req *svc.PlanBuildRequest, s *svc.BuildRunSnapshot) (*svc.StartBuildRequest, error) {
	// Reject incomplete receipts before copying any identifiers.
	if s.GetPhase() != svc.RunPhase_RUN_PHASE_PLANNED || s.GetRunId() == "" || s.GetChildSpaceId() == "" || s.GetPlanDigest() == "" ||
		s.GetDeviceKey() != req.GetDeviceKey() || s.GetWorkspaceKey() != req.GetWorkspaceKey() ||
		s.GetWorkspaceRevision() != req.GetExpectedWorkspaceRevision() || s.GetMode() != req.GetMode() {
		return nil, errors.New("the OS plan is incomplete or no longer matches the selected workspace and Device")
	}
	return &svc.StartBuildRequest{RunId: s.GetRunId(), PlanDigest: s.GetPlanDigest(), ExpectedWorkspaceRevision: s.GetWorkspaceRevision()}, nil
}

// prepareBuild binds planning and optional submission to one host connection.
func (h *osHostConnection) prepareBuild(ctx context.Context, key string, rev uint64, m svc.BuildMode, submit bool) (*svc.BuildRunSnapshot, error) {
	// Freeze the requested inputs and validate the receipt.
	req := &svc.PlanBuildRequest{WorkspaceKey: key, ExpectedWorkspaceRevision: rev, Mode: m, DeviceKey: h.deviceKey}
	plan, err := h.build.PlanBuild(ctx, req)
	if err != nil {
		return nil, errors.Wrap(err, "plan OS build")
	}
	snap := plan.GetSnapshot()
	start, err := checkedOSStart(req, snap)
	if err != nil {
		return nil, err
	}

	// Submit only after the host confirms the exact revision.
	if submit {
		// Start only the plan the host just returned for this workspace and Device.
		result, err := h.build.StartBuild(ctx, start)
		if err != nil {
			return nil, errors.Wrapf(err, "start OS run %s", start.GetRunId())
		}
		snap = result.GetSnapshot()
		if snap.GetRunId() != start.GetRunId() || snap.GetPlanDigest() != start.GetPlanDigest() || snap.GetChildSpaceId() != plan.GetSnapshot().GetChildSpaceId() {
			return nil, errors.Errorf("unexpected submission receipt for run %s", start.GetRunId())
		}
	}
	return snap, nil
}
