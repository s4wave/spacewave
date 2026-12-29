package sandbox_s4fsns_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
)

// TestS4fsNsBuildContainerSpec verifies Env, WorkDir, Mounts, NET_NONE,
// NET_SPACE_ONLY, and CoW overlay defaults on s4fs-ns.
func TestS4fsNsBuildContainerSpec(t *testing.T) {
	// Allow the host directory that holds the bound input and Space socket.
	hostDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inputDir, socketPath := filepath.Join(hostDir, "in"), filepath.Join(hostDir, "space.sock")
	if err := os.Mkdir(inputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socketPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(hostDir)
	if err != nil {
		t.Fatal(err)
	}

	// Verify default NET_NONE and writable CoW overlay translation.
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Oci{
				Oci: &forge_sandbox.OciRoot{ImageRef: "ghcr.io/example/app:latest"},
			},
		},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:     []string{"/bin/sh"},
		Args:           []string{"-c", "id"},
		Workdir:        "/workspace",
		Env:            map[string]string{"Z": "9", "A": "1"},
		MilliCpu:       1000,
		MemoryBytes:    256 << 20,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: inputDir, Target: "/input", ReadOnly: true},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
		},
		Backend: &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{
				SpaceSocketPath:   socketPath,
				SpaceSocketTarget: "/run/spacewave/space.sock",
			},
		},
	}
	req := &forge_sandbox.StartRequest{RuntimeID: "s4fs-1", Spec: spec}

	// Refuse to run without the user namespace a spec asks for.
	spec.GetS4FsNs().UnshareUser = true
	if _, err := sandbox_s4fsns.BuildContainerSpec(req, hostPaths); err == nil || !strings.Contains(err.Error(), "unshare_user") {
		t.Fatalf("BuildContainerSpec with unshare_user: %v", err)
	}
	spec.GetS4FsNs().UnshareUser = false

	// Translate the rest.
	cspec, err := sandbox_s4fsns.BuildContainerSpec(req, hostPaths)
	if err != nil {
		t.Fatalf("BuildContainerSpec failed: %v", err)
	}
	if cspec.ShareHostNetwork || cspec.ReadOnlyRoot {
		t.Fatalf("unexpected isolation flags: %+v", cspec)
	}
	if cspec.WorkDir != "/workspace" || !slices.Equal(cspec.Env, []string{"A=1", "Z=9"}) {
		t.Fatalf("unexpected workdir/env: workdir=%q env=%v", cspec.WorkDir, cspec.Env)
	}
	if len(cspec.Mounts) != 3 || cspec.Mounts[2].Target != "/run/spacewave/space.sock" {
		t.Fatalf("unexpected mounts: %+v", cspec.Mounts)
	}
	if tmp := cspec.Mounts[1]; !tmp.Tmpfs || tmp.Target != "/tmp" || tmp.ReadOnly {
		t.Fatalf("tmpfs mount = %+v, want a writable tmpfs at /tmp", tmp)
	}
	if cspec.MilliCPU != 1000 || cspec.MemoryBytes != 256<<20 {
		t.Fatalf("limits = %d, %d, want 1000, %d", cspec.MilliCPU, cspec.MemoryBytes, 256<<20)
	}

	// Refuse a cgroup outside the sandbox parent.
	spec.GetS4FsNs().CgroupPath = "/sys/fs/cgroup/system.slice"
	if _, err := sandbox_s4fsns.BuildContainerSpec(&forge_sandbox.StartRequest{RuntimeID: "box", Spec: spec}, hostPaths); err == nil {
		t.Fatal("accepted a cgroup outside the sandbox parent")
	}
	spec.GetS4FsNs().CgroupPath = ""

	// Refuse the same request on a Device that allows no host path.
	if _, err := sandbox_s4fsns.BuildContainerSpec(req, nil); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("BuildContainerSpec without an allowlist = %v, want ErrPolicyDenied", err)
	}

	// Refuse a Space socket outside the allowlist on its own.
	onlyInput, err := sandbox_mountpolicy.NewHostPaths(inputDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox_s4fsns.BuildContainerSpec(req, onlyInput); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("BuildContainerSpec with a denied socket = %v, want ErrPolicyDenied", err)
	}

	// Pass on an allowlist, which leaves the container its own network.
	fillSpec := spec.CloneVT()
	fillSpec.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST
	fillSpec.NetworkAllowlist = []string{"proxy.golang.org"}
	fill, err := sandbox_s4fsns.BuildContainerSpec(&forge_sandbox.StartRequest{RuntimeID: "fill", Spec: fillSpec}, hostPaths)
	if err != nil {
		t.Fatal(err)
	}
	if fill.ShareHostNetwork || !slices.Equal(fill.EgressAllowlist, fillSpec.NetworkAllowlist) || len(cspec.EgressAllowlist) != 0 {
		t.Fatalf("allowlists = %v, %v", fill.EgressAllowlist, cspec.EgressAllowlist)
	}

	// Verify NATIVE_KVM is refused by s4fs-ns capabilities without downgrade.
	rt := sandbox_s4fsns.NewRuntime(t.TempDir(), nil)
	sandbox_s4fsns.SetHostCheck(rt, nil)
	caps, err := rt.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kvmSpec := spec.CloneVT()
	kvmSpec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM
	if err := forge_sandbox.ValidateBackendCapabilities(kvmSpec, caps); !errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) {
		t.Fatalf("expected ErrIsolationFloorUnmet for NATIVE_KVM on s4fs-ns, got %v", err)
	}
}

// TestS4fsNsRealDeviceIfPresent exercises /dev/s4fs mount execution when the
// s4fs kernel module is loaded on the Linux host.
func TestS4fsNsRealDeviceIfPresent(t *testing.T) {
	// Check whether /dev/s4fs is available on this host.
	if runtime.GOOS != "linux" {
		t.Skip("s4fs-ns kernel execution requires Linux")
	}
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		t.Skipf("/dev/s4fs not present on host (%v); CoW overlay protocol covered by os/container tests", err)
	}
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}

	// Build a minimal tar root cursor and attempt a start/stop cycle.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cur := sandboxtest.TarRoot(t, map[string]string{"etc/": ""})
	rt := sandbox_s4fsns.NewRuntime(t.TempDir(), nil)
	_, err := rt.Start(ctx, &forge_sandbox.StartRequest{
		RuntimeID:  "s4fs-real-1",
		RootCursor: cur,
		Spec: &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/true"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		},
	})
	if err != nil {
		t.Fatalf("s4fs-ns Start failed: %v", err)
	}
	receipt, err := rt.Stop(ctx, "s4fs-real-1")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("s4fs-ns Stop receipt = %+v, err = %v", receipt, err)
	}
}

// TestS4fsNsUnreadyHostIsUnavailable verifies a host without /dev/s4fs or
// CAP_SYS_ADMIN reports ErrBackendUnavailable from backend selection, which the
// sandbox reconciler treats as "let another Worker claim it" rather than
// failing the sandbox for every Device in the Space.
func TestS4fsNsUnreadyHostIsUnavailable(t *testing.T) {
	rt := sandbox_s4fsns.NewRuntime(t.TempDir(), nil)
	sandbox_s4fsns.SetHostCheck(rt, func() error {
		return forge_sandbox.ErrBackendUnavailable
	})
	reg, err := forge_sandbox.NewRegistry(t.Context(), rt)
	if err != nil {
		t.Fatal(err)
	}
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/bin/true"},
		MilliCpu:       250,
		MemoryBytes:    64 << 20,
		Backend:        &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: &forge_sandbox.S4FsNsBackendConfig{}},
	}
	if _, _, err := reg.Select(t.Context(), spec, nil, ""); !errors.Is(err, forge_sandbox.ErrBackendUnavailable) {
		t.Fatalf("Select on an unready host = %v, want ErrBackendUnavailable", err)
	}
}

// TestS4fsNsBuildContainerSpecWorkerStagedSpaceSocket verifies that a
// Worker-staged SpaceSocketPath in StartRequest.StagedRoots works without any
// operator host-path allowlist, while failing closed when omitted from StagedRoots.
func TestS4fsNsBuildContainerSpecWorkerStagedSpaceSocket(t *testing.T) {
	// Stage a private per-build socket directory outside any operator allowlist.
	sockDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		NetworkMode:    forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
		Entrypoint:     []string{"/usr/bin/bldr"},
		Args:           []string{"frontend-socket"},
		Workdir:        "/workspace",
		MilliCpu:       500,
		MemoryBytes:    256 << 20,
		Backend: &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{ReadOnlyRoot: true},
		},
	}

	// Refuse when StagedRoots does not authorize SpaceSocketPath and hostPaths is nil.
	unauthReq := &forge_sandbox.StartRequest{
		RuntimeID:         "fe-unauth",
		Spec:              spec,
		SpaceSocketPath:   sockDir,
		SpaceSocketTarget: "/run/spacewave",
	}
	if _, err := sandbox_s4fsns.BuildContainerSpec(unauthReq, nil); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("BuildContainerSpec without StagedRoots = %v, want ErrPolicyDenied", err)
	}

	// Accept when the Worker explicitly stages sockDir via StartRequest.StagedRoots.
	stagedReq := &forge_sandbox.StartRequest{
		RuntimeID:         "fe-staged",
		Spec:              spec,
		StagedRoots:       []string{sockDir},
		SpaceSocketPath:   sockDir,
		SpaceSocketTarget: "/run/spacewave",
	}
	cspec, err := sandbox_s4fsns.BuildContainerSpec(stagedReq, nil)
	if err != nil {
		t.Fatalf("BuildContainerSpec with StagedRoots failed: %v", err)
	}
	if len(cspec.Mounts) != 1 || cspec.Mounts[0].Target != "/run/spacewave" || cspec.Mounts[0].Source != sockDir || !cspec.Mounts[0].NoSuidNoDev {
		t.Fatalf("unexpected mounts: %+v", cspec.Mounts)
	}
}
