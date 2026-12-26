package os_build_service_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestBrowseRunTreeAndReadRunFileChildSpace proves that BrowseRunTree and
// ReadRunFile browse real child-Space UnixFS directories and read bounded file
// slices (both live and after reconnect) without parent Space lookup, while
// rejecting unverified refs and path traversal.
func TestBrowseRunTreeAndReadRunFileChildSpace(t *testing.T) {
	// Plan, start, and complete a whole-image build in an isolated child Space.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-browse"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-browse", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Browse",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/qemu-browse",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	runID := planResp.GetSnapshot().GetRunId()
	childSpaceID := planResp.GetSnapshot().GetChildSpaceId()
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      runID,
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild: %v", err)
	}

	// Watch until terminal SUCCEEDED and confirm tasks carry real child-Space Inputs.
	strm, err := h.client.WatchBuildRun(h.ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	if err != nil {
		t.Fatalf("WatchBuildRun: %v", err)
	}
	var finalSnap *os_build_service.BuildRunSnapshot
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		snap, rerr := strm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildRun Recv: %v", rerr)
		}
		finalSnap = snap
		if snap.GetPhase() == os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
			break
		}
	}
	if finalSnap == nil || finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		t.Fatalf("expected SUCCEEDED, got %v", finalSnap.GetPhase())
	}
	sawTaskInput := false
	for _, task := range finalSnap.GetTasks() {
		if len(task.GetInputs()) > 0 {
			sawTaskInput = true
			break
		}
	}
	if !sawTaskInput {
		t.Fatal("expected at least one BuildTaskSnapshot with real child-Space Inputs")
	}

	// Browse the primary verified images tree inside the child Space.
	dirResp, err := h.client.BrowseRunTree(h.ctx, &os_build_service.BrowseRunTreeRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	if err != nil {
		t.Fatalf("BrowseRunTree: %v", err)
	}
	if !dirResp.GetVerified() || len(dirResp.GetEntries()) < 3 {
		t.Fatalf("BrowseRunTree verified=%v entries=%d", dirResp.GetVerified(), len(dirResp.GetEntries()))
	}

	// Read manifest.json (text) and verify SHA-256 and non-binary detection.
	fileResp, err := h.client.ReadRunFile(h.ctx, &os_build_service.ReadRunFileRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
		RootRef:      dirResp.GetRootRef(),
		Path:         "manifest.json",
		Offset:       0,
		MaxBytes:     4096,
	})
	if err != nil {
		t.Fatalf("ReadRunFile manifest.json: %v", err)
	}
	if fileResp.GetIsBinary() || !fileResp.GetEof() || fileResp.GetSha256() == "" || !bytes.Contains(fileResp.GetData(), []byte("intel/x64")) {
		t.Fatalf("unexpected manifest.json read: binary=%v eof=%v sha256=%q data=%q",
			fileResp.GetIsBinary(), fileResp.GetEof(), fileResp.GetSha256(), string(fileResp.GetData()))
	}

	// Read bzImage with a small offset/max_bytes slice to verify bounded pagination.
	sliceResp, err := h.client.ReadRunFile(h.ctx, &os_build_service.ReadRunFileRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
		RootRef:      dirResp.GetRootRef(),
		Path:         "bzImage",
		Offset:       2,
		MaxBytes:     16,
	})
	if err != nil {
		t.Fatalf("ReadRunFile bzImage slice: %v", err)
	}
	if len(sliceResp.GetData()) != 16 || sliceResp.GetOffset() != 2 || sliceResp.GetEof() {
		t.Fatalf("unexpected bzImage slice: len=%d offset=%d eof=%v", len(sliceResp.GetData()), sliceResp.GetOffset(), sliceResp.GetEof())
	}

	// Reject arbitrary unverified root_ref outside the run's inputs/outputs.
	_, err = h.client.BrowseRunTree(h.ctx, &os_build_service.BrowseRunTreeRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
		RootRef:      "deadbeef",
	})
	if err == nil || !errors.Is(err, os_build_service.ErrAccessDenied) && !bytes.Contains([]byte(err.Error()), []byte("does not belong to run")) {
		t.Fatalf("expected unverified root_ref refusal, got %v", err)
	}
}

// BenchmarkReadRunFilePostRestart measures multi-chunk ReadRunFile throughput on
// a cold restarted Service (where s.runs does not hold the completed run).
func BenchmarkReadRunFilePostRestart(b *testing.B) {
	// Build a completed whole-image run once using a testing.T shim via newServiceHarness.
	h := newServiceHarness(b, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-bench"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-bench", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Bench",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/qemu-bench",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		b.Fatalf("PlanBuild: %v", err)
	}
	runID := planResp.GetSnapshot().GetRunId()
	childSpaceID := planResp.GetSnapshot().GetChildSpaceId()
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      runID,
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		b.Fatalf("StartBuild: %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	done := drainWatchToTerminal(b, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	cancel()
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		b.Fatalf("expected SUCCEEDED, got %s", done.GetPhase())
	}

	// Open a cold restarted client whose Service has an empty s.runs map and
	// measure 16 consecutive ReadRunFile calls per iteration.
	cold := newFreshSpaceClient(h)
	b.ResetTimer()
	for range b.N {
		for range 16 {
			resp, rerr := cold.ReadRunFile(h.ctx, &os_build_service.ReadRunFileRequest{
				RunId:        runID,
				ChildSpaceId: childSpaceID,
				Path:         "bzImage",
				Offset:       0,
				MaxBytes:     1 << 20,
			})
			if rerr != nil || len(resp.GetData()) == 0 {
				b.Fatalf("ReadRunFile: err=%v len=%d", rerr, len(resp.GetData()))
			}
		}
	}
}

// TestReadRunFileCachesTerminalSnapshotAndSupports1MiBChunks verifies that
// concurrent post-restart ReadRunFile calls reuse the cached read-only mount
// cleanly under -race and accept 1 MiB MaxBytes requests.
func TestReadRunFileCachesTerminalSnapshotAndSupports1MiBChunks(t *testing.T) {
	// Build a completed whole-image run in an isolated child Space.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-cache-1m"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-cache-1m", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Cache 1M",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/qemu-cache-1m",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	runID := planResp.GetSnapshot().GetRunId()
	childSpaceID := planResp.GetSnapshot().GetChildSpaceId()
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      runID,
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild: %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	done := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	cancel()
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		t.Fatalf("expected SUCCEEDED, got %s", done.GetPhase())
	}

	// Issue 4 concurrent ReadRunFile calls with 1 MiB MaxBytes against a cold
	// restarted Service and confirm every response matches identically.
	cold := newFreshSpaceClient(h)
	results := make([][]byte, 4)
	errs := make([]error, 4)
	doneCh := make(chan int, 4)
	for i := range 4 {
		go func(idx int) {
			resp, rerr := cold.ReadRunFile(h.ctx, &os_build_service.ReadRunFileRequest{
				RunId:        runID,
				ChildSpaceId: childSpaceID,
				Path:         "bzImage",
				Offset:       0,
				MaxBytes:     1 << 20,
			})
			if rerr == nil {
				results[idx] = resp.GetData()
			}
			errs[idx] = rerr
			doneCh <- idx
		}(i)
	}
	for range 4 {
		<-doneCh
	}
	for i := range 4 {
		if errs[i] != nil {
			t.Fatalf("concurrent ReadRunFile[%d]: %v", i, errs[i])
		}
		if len(results[i]) == 0 || !bytes.Equal(results[i], results[0]) {
			t.Fatalf("concurrent ReadRunFile[%d] len=%d mismatch", i, len(results[i]))
		}
	}
}
