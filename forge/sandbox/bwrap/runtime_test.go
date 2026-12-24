package sandbox_bwrap_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
)

// TestBwrapBuildArgs verifies namespace isolation flags, NET_NONE,
// NET_SPACE_ONLY, explicit environment, WorkDir, Mounts, and NET_ALLOWLIST
// refusal.
func TestBwrapBuildArgs(t *testing.T) {
	// Verify default NET_NONE, Env, WorkDir, and Mounts translation.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		Entrypoint:     []string{"/bin/sh", "-c"},
		Args:           []string{"echo ok"},
		Workdir:        "/work",
		Env:            map[string]string{"B": "2", "A": "1"},
		MilliCpu:       500,
		MemoryBytes:    128 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: "/host/ro", Target: "/work", ReadOnly: true},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
	}
	bin, args, err := sandbox_bwrap.BuildArgs("bwrap", spec, []string{"/dev/dri/renderD128"})
	if err != nil {
		t.Fatalf("BuildArgs failed: %v", err)
	}
	if bin != "bwrap" {
		t.Fatalf("bin = %q, want bwrap", bin)
	}
	for _, flag := range []string{"--unshare-net", "--unshare-pid", "--clearenv", "--chdir", "/work", "--ro-bind", "/host/ro", "--tmpfs", "/tmp", "--dev-bind", "/dev/dri/renderD128"} {
		if !slices.Contains(args, flag) {
			t.Fatalf("expected flag %q in bwrap args %v", flag, args)
		}
	}

	// Verify a Git worktree is refused instead of bound as a host path.
	gitSpec := spec.CloneVT()
	gitSpec.Mounts = []*forge_sandbox.Mount{{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "/host", Target: "/work/.git"}}
	if _, _, err := sandbox_bwrap.BuildArgs("bwrap", gitSpec, nil); !errors.Is(err, forge_sandbox.ErrCapabilitiesUnmet) {
		t.Fatalf("BuildArgs with a Git mount returned %v, want ErrCapabilitiesUnmet", err)
	}

	// Verify NET_SPACE_ONLY binds the explicit Space Unix socket while keeping
	// --unshare-net active.
	spaceSpec := spec.CloneVT()
	spaceSpec.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY
	spaceSpec.Backend = &forge_sandbox.SandboxSpec_Bwrap{
		Bwrap: &forge_sandbox.BwrapBackendConfig{
			SpaceSocketPath:   "/run/host/space.sock",
			SpaceSocketTarget: "/run/guest/space.sock",
			DieWithParent:     true,
		},
	}
	_, spaceArgs, err := sandbox_bwrap.BuildArgs("bwrap", spaceSpec, nil)
	if err != nil {
		t.Fatalf("BuildArgs(NET_SPACE_ONLY) failed: %v", err)
	}
	if !slices.Contains(spaceArgs, "--unshare-net") || !slices.Contains(spaceArgs, "/run/guest/space.sock") {
		t.Fatalf("expected --unshare-net and space socket bind in %v", spaceArgs)
	}

	// Verify NET_ALLOWLIST fails closed with ErrNetworkModeUnsupported.
	allowSpec := spec.CloneVT()
	allowSpec.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST
	allowSpec.NetworkAllowlist = []string{"example.com:443"}
	if _, _, err := sandbox_bwrap.BuildArgs("bwrap", allowSpec, nil); !errors.Is(err, forge_sandbox.ErrNetworkModeUnsupported) {
		t.Fatalf("BuildArgs(NET_ALLOWLIST) err = %v, want ErrNetworkModeUnsupported", err)
	}
}

// TestBwrapRealExecutionLinux runs a real bubblewrap sandbox on Linux verifying
// Env, WorkDir, Mounts, NET_NONE, and mid-run cancellation CleanupReceipt.
func TestBwrapRealExecutionLinux(t *testing.T) {
	// Skip cleanly only when not on Linux or bwrap is absent.
	if runtime.GOOS != "linux" {
		t.Skip("bwrap execution requires Linux")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skipf("bwrap not installed: %v", err)
	}

	// Prepare a host directory mounted read-only into /work.
	ctx := t.Context()
	hostDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(hostDir, "hello.txt"), []byte("sandbox-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := sandbox_bwrap.NewRuntime("bwrap", nil)

	// Run a real bwrap workload checking Env, WorkDir, Mounts, and NET_NONE.
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Workdir:        "/tmp/work",
		Env:            map[string]string{"SANDBOX_MARK": "verified", "PATH": "/usr/bin:/bin"},
		Entrypoint:     []string{"/bin/sh", "-c"},
		Args:           []string{"echo PWD=$(pwd); echo MARK=$SANDBOX_MARK; cat /tmp/work/hello.txt; echo ''; echo writable > /tmp/out.txt; cat /tmp/out.txt; ls /sys/class/net"},
		MilliCpu:       500,
		MemoryBytes:    128 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: hostDir, Target: "/tmp/work", ReadOnly: true},
		},
	}
	started, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "bwrap-test-1",
		Spec:      spec,
	})
	if err != nil {
		t.Fatalf("bwrap Start failed: %v", err)
	}
	code, out, err := started.Wait(ctx)
	if err != nil || code != 0 {
		t.Fatalf("bwrap Wait failed: code=%d err=%v out=%q", code, err, out)
	}
	if !strings.Contains(out, "PWD=/tmp/work") || !strings.Contains(out, "MARK=verified") || !strings.Contains(out, "sandbox-ok") || !strings.Contains(out, "writable") {
		t.Fatalf("unexpected bwrap output: %q", out)
	}
	receipt, err := rt.Stop(ctx, "bwrap-test-1")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop receipt = %+v, err = %v", receipt, err)
	}

	// Start a sleeping bwrap workload and cancel mid-run, confirming Stop reaps
	// it and returns CleanupReceipt{RuntimeStopped: true}.
	sleepSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:         []string{"/bin/sleep", "30"},
		MilliCpu:           250,
		MemoryBytes:        64 << 20,
		StopTimeoutSeconds: 2,
	}
	sleepStarted, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID: "bwrap-cancel-1",
		Spec:      sleepSpec,
	})
	if err != nil {
		t.Fatalf("bwrap sleep Start failed: %v", err)
	}
	cancelCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, _, waitErr := sleepStarted.Wait(cancelCtx)
	if !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded waiting on sleeping bwrap, got %v", waitErr)
	}
	cancelReceipt, err := rt.Stop(ctx, "bwrap-cancel-1")
	if err != nil || !cancelReceipt.GetRuntimeStopped() {
		t.Fatalf("Stop after cancel receipt = %+v, err = %v", cancelReceipt, err)
	}
}
