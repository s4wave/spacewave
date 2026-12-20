package os_build_service_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestWatchBuildTaskLogsLiveAndReconnect proves that WatchBuildTaskLogs
// delivers live compiler lines BEFORE a compile step exits, and that
// reconnecting with after_seq resumes with zero gaps and zero duplicates.
func TestWatchBuildTaskLogsLiveAndReconnect(t *testing.T) {
	// Gate compile mid-flight so the test can observe live output before exit.
	releaseCompile := make(chan struct{})
	compileEmitted := make(chan struct{}, 1)
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		_ map[string]string,
		outDir string,
	) (int, string, error) {
		step := req.Spec.GetEnv()["SW_STEP"]
		switch step {
		case "solve":
			if err := os.MkdirAll(filepath.Join(outDir, "resolved"), 0o755); err != nil {
				return 1, "", err
			}
			_ = os.WriteFile(filepath.Join(outDir, "resolved", ".config"), []byte("BR2_x86_64=y\n"), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "show-info.json"), []byte(`{"busybox":{"type":"target","version":"1.36.1","dependencies":[]}}`), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "solve.log"), []byte("solve ok\n"), 0o644)
			return 0, "", nil
		case "compile":
			if req.Stdout != nil {
				_, _ = io.WriteString(req.Stdout, ">>> busybox 1.36.1 Building\nCC init/main.o\n")
			}
			select {
			case compileEmitted <- struct{}{}:
			default:
			}
			select {
			case <-releaseCompile:
			case <-ctx.Done():
				return 1, "", ctx.Err()
			}
			if req.Stdout != nil {
				_, _ = io.WriteString(req.Stdout, "LD vmlinux\n>>> busybox 1.36.1 Installing\n")
			}
			if err := os.MkdirAll(filepath.Join(outDir, "built"), 0o755); err != nil {
				return 1, "", err
			}
			_ = os.WriteFile(filepath.Join(outDir, "built", "bzImage"), append([]byte{0x4d, 0x5a}, make([]byte, 512)...), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "build.log"), []byte("CC init/main.o\nLD vmlinux\n"), 0o644)
			return 0, "", nil
		case "assemble":
			if err := os.MkdirAll(filepath.Join(outDir, "images"), 0o755); err != nil {
				return 1, "", err
			}
			_ = os.WriteFile(filepath.Join(outDir, "images", "bzImage"), append([]byte{0x4d, 0x5a}, make([]byte, 512)...), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "manifest.json"), []byte(`{"board":"intel/x64"}`), 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "assemble.log"), []byte("assemble ok\n"), 0o644)
			return 0, "", nil
		default:
			return 0, "", nil
		}
	})

	// Plan and start a whole-image build through the real StarPC service harness.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-logs"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-logs", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Logs",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/qemu-logs",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"bzImage"},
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

	// Open the first WatchBuildTaskLogs stream and confirm live lines arrive BEFORE exit.
	watch1Ctx, cancel1 := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel1()
	strm1, err := h.client.WatchBuildTaskLogs(watch1Ctx, &os_build_service.WatchBuildTaskLogsRequest{
		RunId:            runID,
		ChildSpaceId:     childSpaceID,
		TaskName:         "compile",
		AfterSeq:         0,
		Follow:           true,
		IncludeFinalTail: true,
	})
	if err != nil {
		t.Fatalf("WatchBuildTaskLogs #1: %v", err)
	}
	var seen1 []*os_build_service.BuildLogLine
	var lastSeq uint64
	for len(seen1) < 2 {
		resp, rerr := strm1.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildTaskLogs #1 Recv before exit: %v", rerr)
		}
		if resp.GetComplete() {
			t.Fatal("compile completed before releaseCompile was closed")
		}
		for _, line := range resp.GetLines() {
			if line.GetSeq() <= lastSeq {
				t.Fatalf("non-monotonic seq %d <= %d", line.GetSeq(), lastSeq)
			}
			lastSeq = line.GetSeq()
			seen1 = append(seen1, line)
		}
	}
	// Disconnect mid-flight, then unblock compile to emit remaining lines and exit.
	cancel1()
	close(releaseCompile)

	// Reconnect with after_seq=lastSeq and verify zero gaps and zero duplicates.
	watch2Ctx, cancel2 := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel2()
	strm2, err := h.client.WatchBuildTaskLogs(watch2Ctx, &os_build_service.WatchBuildTaskLogsRequest{
		RunId:            runID,
		ChildSpaceId:     childSpaceID,
		TaskName:         "compile",
		AfterSeq:         lastSeq,
		Follow:           true,
		IncludeFinalTail: true,
	})
	if err != nil {
		t.Fatalf("WatchBuildTaskLogs #2: %v", err)
	}
	var seen2 []*os_build_service.BuildLogLine
	for {
		resp, rerr := strm2.Recv()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatalf("WatchBuildTaskLogs #2 Recv: %v", rerr)
		}
		for _, line := range resp.GetLines() {
			if line.GetSeq() <= lastSeq {
				t.Fatalf("duplicate/out-of-order seq %d <= %d after reconnect", line.GetSeq(), lastSeq)
			}
			if line.GetSeq() != lastSeq+1 {
				t.Fatalf("gap in seq: got %d, want %d", line.GetSeq(), lastSeq+1)
			}
			lastSeq = line.GetSeq()
			seen2 = append(seen2, line)
		}
		if resp.GetComplete() {
			break
		}
	}

	// Verify all four live lines arrived across the two streams with exact ordering.
	all := make([]string, 0, len(seen1)+len(seen2))
	for _, l := range append(seen1, seen2...) {
		all = append(all, l.GetText())
	}
	joined := strings.Join(all, "\n")
	for _, want := range []string{">>> busybox 1.36.1 Building", "CC init/main.o", "LD vmlinux", ">>> busybox 1.36.1 Installing"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected line %q in:\n%s", want, joined)
		}
	}
}
