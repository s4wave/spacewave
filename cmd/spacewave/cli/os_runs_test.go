//go:build !js

package spacewave_cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// fakeOSBuildClient is an in-memory OSBuildService client for CLI unit tests.
type fakeOSBuildClient struct {
	os_build_service.SRPCOSBuildServiceClient
	// watchSnapshots holds snapshots streamed by WatchBuildRun.
	watchSnapshots []*os_build_service.BuildRunSnapshot
	// watchErr is an optional error returned by WatchBuildRun.
	watchErr error
	// inspectResp is returned by InspectArtifactTree.
	inspectResp *os_build_service.InspectArtifactTreeResponse
}

// WatchBuildRun returns an in-memory snapshot stream.
func (f *fakeOSBuildClient) WatchBuildRun(
	_ context.Context,
	_ *os_build_service.WatchBuildRunRequest,
) (os_build_service.SRPCOSBuildService_WatchBuildRunClient, error) {
	if f.watchErr != nil {
		return nil, f.watchErr
	}
	return &fakeOSWatchStream{snapshots: f.watchSnapshots}, nil
}

// InspectArtifactTree returns the fixture artifact inspection response.
func (f *fakeOSBuildClient) InspectArtifactTree(
	_ context.Context,
	_ *os_build_service.InspectArtifactTreeRequest,
) (*os_build_service.InspectArtifactTreeResponse, error) {
	if f.inspectResp == nil {
		return nil, errors.New("no fixture artifact response")
	}
	return f.inspectResp, nil
}

// fakeOSWatchStream replays a fixed slice of BuildRunSnapshots.
type fakeOSWatchStream struct {
	os_build_service.SRPCOSBuildService_WatchBuildRunClient
	// snapshots is the ordered slice of snapshots to emit.
	snapshots []*os_build_service.BuildRunSnapshot
	// idx tracks the next snapshot index.
	idx int
}

// Recv returns the next fixture snapshot or io.EOF.
func (s *fakeOSWatchStream) Recv() (*os_build_service.BuildRunSnapshot, error) {
	if s.idx >= len(s.snapshots) {
		return nil, io.EOF
	}
	snap := s.snapshots[s.idx]
	s.idx++
	return snap, nil
}

// Close is a no-op for the in-memory fixture stream.
func (s *fakeOSWatchStream) Close() error {
	return nil
}

// fakeDeviceResourceClient is a minimal DeviceResourceService fixture for AccessOSServices checks.
type fakeDeviceResourceClient struct {
	s4wave_device.SRPCDeviceResourceServiceClient
	// resp is returned by AccessOSServices.
	resp *s4wave_device.AccessOSServicesResponse
	// err is returned by AccessOSServices when non-nil.
	err error
}

// AccessOSServices returns the fixture response or error.
func (f *fakeDeviceResourceClient) AccessOSServices(
	_ context.Context,
	_ *s4wave_device.AccessOSServicesRequest,
) (*s4wave_device.AccessOSServicesResponse, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.resp, nil
}

// makeReadyOSHostDevice builds a valid, selectable Linux OS Host Device fixture for spaceID.
func makeReadyOSHostDevice(spaceID string) *s4wave_device.Device {
	protoID, _ := s4wave_device.OSServicesProtocolID(spaceID)
	return &s4wave_device.Device{
		PeerId:     "12D3KooWTestOSHostPeer",
		Label:      "thumper",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "os-host-" + spaceID,
				Kind:  s4wave_device.DeviceCapabilityKindOSHost,
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Link: &s4wave_device.DeviceCapabilityLink{
					ProtocolId: string(protoID),
				},
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				OsHost: &s4wave_device.DeviceOSHostCapability{
					SpaceId:        spaceID,
					Services:       s4wave_device.AllowedOSServiceIDs(),
					AuthoringReady: true,
					SourcesReady:   true,
					BuildReady:     true,
					BwrapAvailable: true,
				},
			},
		},
	}
}

// TestOSCLIFlagsValidation verifies CLI flag checks for runs, inspect, watch, and cancel.
func TestOSCLIFlagsValidation(t *testing.T) {
	// Build the standalone os command app for flag testing without a daemon.
	runCLI := func(args ...string) error {
		app := &cli.App{
			Name:     "spacewave",
			Commands: []*cli.Command{newOSCommand(nil)},
		}
		return app.Run(append([]string{"spacewave", "os"}, args...))
	}

	// Verify explicit --device requirement (no silent local fallback).
	if err := runCLI("runs"); err == nil || !strings.Contains(err.Error(), "--device is required") {
		t.Fatalf("runs without --device: got %v, want explicit --device error", err)
	}

	// Verify invalid --phase and --output flags fail before daemon connect.
	if err := runCLI("runs", "--phase", "bogus"); err == nil || !strings.Contains(err.Error(), "unknown --phase") {
		t.Fatalf("runs with bogus --phase: got %v", err)
	}
	if err := runCLI("runs", "-o", "xml"); err == nil || !strings.Contains(err.Error(), "unsupported --output") {
		t.Fatalf("runs with bogus --output: got %v", err)
	}

	// Verify inspect selection flag rules.
	if err := runCLI("inspect"); err == nil || !strings.Contains(err.Error(), "requires <run-id>") {
		t.Fatalf("inspect without run-id or --latest: got %v", err)
	}
	if err := runCLI("inspect", "--latest", "run-1"); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("inspect with both run-id and --latest: got %v", err)
	}
	if err := runCLI("inspect", "--allow-stale", "run-1"); err == nil || !strings.Contains(err.Error(), "--allow-stale only applies") {
		t.Fatalf("inspect with --allow-stale without --latest: got %v", err)
	}

	// Verify watch and cancel require <run-id>.
	if err := runCLI("watch"); err == nil || !strings.Contains(err.Error(), "requires <run-id>") {
		t.Fatalf("watch without run-id: got %v", err)
	}
	if err := runCLI("cancel"); err == nil || !strings.Contains(err.Error(), "requires <run-id>") {
		t.Fatalf("cancel without run-id: got %v", err)
	}
}

// TestOSHostValidationAndSpaceBinding verifies explicit Device and Space validation.
func TestOSHostValidationAndSpaceBinding(t *testing.T) {
	// Accept a ready os-host Device targeting the mounted Space.
	spaceID := "01ma72avpxsrv258dne8q9nbqb"
	ready := makeReadyOSHostDevice(spaceID)
	if _, err := validateOSHostDevice(ready, "devices/thumper", spaceID); err != nil {
		t.Fatalf("expected ready OS Host to pass validation, got: %v", err)
	}

	// Reject a Device whose os-host capability targets a different Space.
	if _, err := validateOSHostDevice(ready, "devices/thumper", "other-space"); err == nil || !strings.Contains(err.Error(), "targets Space") {
		t.Fatalf("expected Space mismatch error, got: %v", err)
	}

	// Reject a revoked Device.
	revoked := makeReadyOSHostDevice(spaceID)
	revoked.RevokedAt = timestamppb.New(time.Now())
	if _, err := validateOSHostDevice(revoked, "devices/thumper", spaceID); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revoked Device error, got: %v", err)
	}

	// Reject a Device missing Bubblewrap readiness.
	noBwrap := makeReadyOSHostDevice(spaceID)
	noBwrap.Capabilities[0].OsHost.BwrapAvailable = false
	if _, err := validateOSHostDevice(noBwrap, "devices/thumper", spaceID); err == nil || !strings.Contains(err.Error(), "Bubblewrap") {
		t.Fatalf("expected Bubblewrap readiness error, got: %v", err)
	}

	// Reject AccessOSServices responses with Space mismatch or empty resource ID.
	mismatchSvc := &fakeDeviceResourceClient{
		resp: &s4wave_device.AccessOSServicesResponse{ResourceId: 7, SpaceId: "wrong-space"},
	}
	if _, err := openRemoteOSServicesResource(t.Context(), mismatchSvc, spaceID); err == nil || !strings.Contains(err.Error(), "instead of expected Space") {
		t.Fatalf("expected AccessOSServices Space mismatch error, got: %v", err)
	}
	zeroResSvc := &fakeDeviceResourceClient{
		resp: &s4wave_device.AccessOSServicesResponse{ResourceId: 0, SpaceId: spaceID},
	}
	if _, err := openRemoteOSServicesResource(t.Context(), zeroResSvc, spaceID); err == nil || !strings.Contains(err.Error(), "empty resource ID") {
		t.Fatalf("expected empty resource ID error, got: %v", err)
	}
}

// TestOSStaleRunSelection verifies stale run fencing on --latest and explicit selection.
func TestOSStaleRunSelection(t *testing.T) {
	// Fixture with a newest run whose workspace revision lags behind the current Space World.
	runs := []*os_build_service.BuildRunSnapshot{
		{
			RunId:             "run-old-rev",
			WorkspaceKey:      "os/workspace/main",
			WorkspaceRevision: 2,
			Phase:             os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
			OutputsVerified:   true,
		},
		{
			RunId:             "run-explicit-stale",
			WorkspaceKey:      "os/workspace/main",
			WorkspaceRevision: 1,
			Phase:             os_build_service.RunPhase_RUN_PHASE_STALE,
			Outcome: &os_build_service.BuildRunSnapshot_Stale{
				Stale: &os_build_service.RunOutcomeStale{
					Reason:          "workspace updated",
					PlannedRevision: 1,
					CurrentRevision: 3,
				},
			},
		},
	}
	workspaceRevs := map[string]uint64{"os/workspace/main": 3}

	// Refuse --latest when the newest run is stale by workspace revision.
	if _, err := selectBuildRunFromList(runs, "", true, false, workspaceRevs); err == nil || !strings.Contains(err.Error(), "is stale") {
		t.Fatalf("expected stale refusal on --latest, got: %v", err)
	}

	// Permit --latest when --allow-stale is explicitly set.
	got, err := selectBuildRunFromList(runs, "", true, true, workspaceRevs)
	if err != nil || got.GetRunId() != "run-old-rev" {
		t.Fatalf("expected --latest --allow-stale to return run-old-rev, got (%v, %v)", got, err)
	}

	// Permit explicit run-id selection even for RUN_PHASE_STALE runs.
	got, err = selectBuildRunFromList(runs, "run-explicit-stale", false, false, workspaceRevs)
	if err != nil || got.GetRunId() != "run-explicit-stale" {
		t.Fatalf("expected explicit stale run lookup to succeed, got (%v, %v)", got, err)
	}

	// Verify summary list flags stale runs clearly.
	var buf bytes.Buffer
	writeOSRunList(&buf, runs, workspaceRevs)
	if !strings.Contains(buf.String(), "succeeded (stale)") {
		t.Fatalf("expected stale indicator in run list output:\n%s", buf.String())
	}
}

// TestOSWatchTerminalFailureAndVerifiedSuccess verifies watch never invents success.
func TestOSWatchTerminalFailureAndVerifiedSuccess(t *testing.T) {
	// Terminal failure must return an error naming the failing task and reason.
	failedClient := &fakeOSBuildClient{
		watchSnapshots: []*os_build_service.BuildRunSnapshot{
			{RunId: "run-fail", Phase: os_build_service.RunPhase_RUN_PHASE_RUNNING},
			{
				RunId: "run-fail",
				Phase: os_build_service.RunPhase_RUN_PHASE_FAILED,
				Outcome: &os_build_service.BuildRunSnapshot_Failed{
					Failed: &os_build_service.RunOutcomeFailed{
						Reason:         "compile exited 2",
						FailedTaskName: "compile",
					},
				},
			},
		},
	}
	var failOut bytes.Buffer
	err := runOSWatch(t.Context(), failedClient, &os_build_service.WatchBuildRunRequest{RunId: "run-fail"}, &failOut, "text", false)
	if err == nil || !strings.Contains(err.Error(), "task compile: compile exited 2") {
		t.Fatalf("expected terminal failure error, got: %v", err)
	}

	// SUCCEEDED without outputs_verified=true must be rejected (never invent success).
	unverifiedClient := &fakeOSBuildClient{
		watchSnapshots: []*os_build_service.BuildRunSnapshot{
			{
				RunId:           "run-unverified",
				Phase:           os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
				OutputsVerified: false,
			},
		},
	}
	var unverifiedOut bytes.Buffer
	err = runOSWatch(t.Context(), unverifiedClient, &os_build_service.WatchBuildRunRequest{RunId: "run-unverified"}, &unverifiedOut, "text", false)
	if err == nil || !strings.Contains(err.Error(), "outputs_verified=true") {
		t.Fatalf("expected unverified SUCCEEDED to fail, got: %v", err)
	}

	// Non-terminal EOF must return an error.
	eofClient := &fakeOSBuildClient{
		watchSnapshots: []*os_build_service.BuildRunSnapshot{
			{RunId: "run-eof", Phase: os_build_service.RunPhase_RUN_PHASE_RUNNING},
		},
	}
	var eofOut bytes.Buffer
	err = runOSWatch(t.Context(), eofClient, &os_build_service.WatchBuildRunRequest{RunId: "run-eof"}, &eofOut, "text", false)
	if err == nil || !strings.Contains(err.Error(), "before reaching a terminal phase") {
		t.Fatalf("expected non-terminal EOF error, got: %v", err)
	}

	// Verified terminal success must return nil.
	okClient := &fakeOSBuildClient{
		watchSnapshots: []*os_build_service.BuildRunSnapshot{
			{
				RunId:           "run-ok",
				Phase:           os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
				OutputsVerified: true,
				Outcome: &os_build_service.BuildRunSnapshot_Succeeded{
					Succeeded: &os_build_service.RunOutcomeSucceeded{
						PrimaryOutputStep:     "assemble",
						PrimaryOutputTree:     "images",
						PrimaryManifestDigest: "abcdef1234567890",
						VerifiedArtifactCount: 1,
					},
				},
			},
		},
	}
	var okOut bytes.Buffer
	if err := runOSWatch(t.Context(), okClient, &os_build_service.WatchBuildRunRequest{RunId: "run-ok"}, &okOut, "text", false); err != nil {
		t.Fatalf("expected verified SUCCEEDED watch to pass, got: %v", err)
	}
}

// TestOSInspectVerifiedOutputsRendering verifies default summary vs deeper evidence flags.
func TestOSInspectVerifiedOutputsRendering(t *testing.T) {
	// Build a verified succeeded run fixture with task, log, and artifact evidence.
	snap := &os_build_service.BuildRunSnapshot{
		RunId:             "run-verified",
		WorkspaceKey:      "os/workspace/main",
		WorkspaceRevision: 4,
		Mode:              os_build_service.BuildMode_BUILD_MODE_GRAPH,
		Phase:             os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
		OutputsVerified:   true,
		DeviceKey:         "devices/thumper",
		Tasks: []*os_build_service.BuildTaskSnapshot{
			{
				Name:           "busybox",
				Kind:           "package",
				State:          "COMPLETE",
				PassCount:      0,
				CachedFromTask: "forge/tasks/prev-busybox",
				Complete:       true,
				Logs:           []string{"reused cached busybox output"},
			},
		},
		Outcome: &os_build_service.BuildRunSnapshot_Succeeded{
			Succeeded: &os_build_service.RunOutcomeSucceeded{
				PrimaryOutputStep:     "assemble",
				PrimaryOutputTree:     "images",
				PrimaryManifestDigest: "0123456789abcdef",
				VerifiedArtifactCount: 1,
			},
		},
	}
	inspected := &os_build_service.InspectArtifactTreeResponse{
		Verified: true,
		Manifest: &os_build_service.ArtifactTreeManifest{
			Name:       "images",
			RootRef:    "ref-images-root",
			EntryCount: 1,
			TotalBytes: 4096,
			Digest:     "0123456789abcdef",
			Entries: []*os_build_service.ArtifactEntry{
				{
					Path:   "bzImage",
					Size:   4096,
					Mode:   0o644,
					Sha256: "deadbeef",
				},
			},
		},
	}

	// Default inspect prints summary without task/artifact details.
	var summaryBuf bytes.Buffer
	writeOSRunInspect(&summaryBuf, snap, nil, 4, true, &osRunInspectOpts{})
	if strings.Contains(summaryBuf.String(), "\nTasks:\n") || strings.Contains(summaryBuf.String(), "bzImage") {
		t.Fatalf("default inspect should be concise summary only:\n%s", summaryBuf.String())
	}

	// Deeper evidence flags render tasks, logs, and verified artifact entries.
	var deepBuf bytes.Buffer
	writeOSRunInspect(&deepBuf, snap, inspected, 4, true, &osRunInspectOpts{
		showTasks:     true,
		showLogs:      true,
		showArtifacts: true,
		showEntries:   true,
	})
	deep := deepBuf.String()
	for _, want := range []string{"busybox", "reused cached busybox output", "ref-images-root", "bzImage", "deadbeef"} {
		if !strings.Contains(deep, want) {
			t.Fatalf("expected %q in deep inspect output:\n%s", want, deep)
		}
	}
}

// TestOSPlanFence ensures neither a changed Device nor a stale revision can be submitted.
func TestOSPlanFence(t *testing.T) {
	req := &os_build_service.PlanBuildRequest{WorkspaceKey: "w", ExpectedWorkspaceRevision: 7, DeviceKey: "d", Mode: os_build_service.BuildMode_BUILD_MODE_GRAPH}
	s := &os_build_service.BuildRunSnapshot{WorkspaceKey: "w", WorkspaceRevision: 7, DeviceKey: "d", Mode: req.GetMode(), Phase: os_build_service.RunPhase_RUN_PHASE_PLANNED, RunId: "r", ChildSpaceId: "child", PlanDigest: "frozen"}
	start, err := checkedOSStart(req, s)
	if err != nil || start.GetPlanDigest() != "frozen" || start.GetExpectedWorkspaceRevision() != 7 || start.GetRunId() != "r" {
		t.Fatalf("start=%v err=%v", start, err)
	}
	for _, mutate := range []func(*os_build_service.BuildRunSnapshot){
		func(v *os_build_service.BuildRunSnapshot) { v.WorkspaceRevision++ },
		func(v *os_build_service.BuildRunSnapshot) { v.DeviceKey = "other" },
		func(v *os_build_service.BuildRunSnapshot) { v.PlanDigest = "" },
		func(v *os_build_service.BuildRunSnapshot) { v.ChildSpaceId = "" },
		func(v *os_build_service.BuildRunSnapshot) { v.Phase = os_build_service.RunPhase_RUN_PHASE_RUNNING },
	} {
		stale := s.CloneVT()
		mutate(stale)
		if _, err := checkedOSStart(req, stale); err == nil {
			t.Fatalf("accepted mismatched plan %v", stale)
		}
	}
}

// TestOSCanceledTaskSummary covers a run canceled while passes are draining.
func TestOSCanceledTaskSummary(t *testing.T) {
	snap := &os_build_service.BuildRunSnapshot{
		Phase: os_build_service.RunPhase_RUN_PHASE_CANCELED,
		Tasks: []*os_build_service.BuildTaskSnapshot{
			{Name: "skeleton", Complete: true},
			{Name: "xz", Complete: true, Canceled: true},
			{Name: "zip", Complete: true, Failed: true},
			{Name: "zstd", State: "TaskState_RUNNING"},
		},
	}
	if got := formatOSTaskCounts(snap); got != "1/4 complete, 1 failed, 1 canceled, 1 unfinished at cancellation" {
		t.Fatal(got)
	}

	var out bytes.Buffer
	writeOSTaskTable(&out, snap, "zstd")
	if strings.Contains(out.String(), "RUNNING") || !strings.Contains(out.String(), "unfinished at cancellation") {
		t.Fatal(out.String())
	}
}
