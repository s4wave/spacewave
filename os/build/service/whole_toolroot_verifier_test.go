package os_build_service_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestD7WholeModePlanBuildUsesSharedToolRootVerifier verifies D7: repeated
// whole-mode PlanBuild calls share Service.toolRootVerifier alongside graph
// mode, and an in-place same-size ToolRoot tamper with backdated mtime still
// fails closed with ErrToolRootDigestMismatch.
func TestD7WholeModePlanBuildUsesSharedToolRootVerifier(t *testing.T) {
	// Boot the service harness with a scripted show-info responder so both whole
	// and graph PlanBuild calls exercise the same Service.toolRootVerifier.
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(sampleShowInfoJSON), nil
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("d7-whole-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/d7-whole", &os_workspace.SkiffOSWorkspace{
		Name:                  "D7 Whole Verifier",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "8888888888888888888888888888888888888888888888888888888888888888",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
	})

	// Run two repeated whole-mode PlanBuild calls and a graph-mode PlanBuild
	// against the same unchanged ToolRoot.
	var firstDigest string
	for i := range 2 {
		resp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: "os/workspace/d7-whole",
			Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:    "device/builder-1",
		})
		if err != nil {
			t.Fatalf("whole PlanBuild(%d): %v", i, err)
		}
		if i == 0 {
			firstDigest = resp.GetSnapshot().GetInputDigest()
		} else if got := resp.GetSnapshot().GetInputDigest(); got != firstDigest {
			t.Fatalf("repeat whole PlanBuild InputDigest = %s, want %s", got, firstDigest)
		}
	}
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/d7-whole",
		Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:    "device/builder-1",
	}); err != nil {
		t.Fatalf("shared-verifier graph PlanBuild: %v", err)
	}

	// Tamper with a ToolRoot file in-place using the exact same byte length and
	// backdate its mtime; whole-mode PlanBuild must invalidate via ctime and fail closed.
	targetFile := filepath.Join(h.toolRoot.HostPath, "bin", "tool-marker")
	origInfo, err := os.Stat(targetFile)
	if err != nil {
		t.Fatalf("stat toolroot file: %v", err)
	}
	origBytes, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("read toolroot file: %v", err)
	}
	tampered := slices.Clone(origBytes)
	tampered[len(tampered)-1] ^= 0x01
	if err := os.WriteFile(targetFile, tampered, origInfo.Mode().Perm()); err != nil {
		t.Fatalf("tamper toolroot file: %v", err)
	}
	if err := os.Chtimes(targetFile, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatalf("backdate toolroot mtime: %v", err)
	}
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/d7-whole",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build.ErrToolRootDigestMismatch.Error()) {
		t.Fatalf("expected same-size backdated-mtime tamper to fail closed with %v, got %v", os_build.ErrToolRootDigestMismatch, err)
	}
}
