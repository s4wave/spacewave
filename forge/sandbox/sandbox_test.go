package forge_sandbox_test

import (
	"context"
	"errors"
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// stubRuntime is a minimal SandboxRuntime test double advertising fixed
// capabilities.
type stubRuntime struct {
	caps *forge_sandbox.BackendCapabilities
}

// Capabilities returns the stub's fixed capabilities.
func (s *stubRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return s.caps, nil
}

// Start is unused in selection tests.
func (s *stubRuntime) Start(_ context.Context, _ *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Stop returns a confirmed CleanupReceipt.
func (s *stubRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	return &forge_runtime.CleanupReceipt{RuntimeIdentity: runtimeID, RuntimeStopped: true}, nil
}

// Attach is unused in selection tests.
func (s *stubRuntime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unused in selection tests.
func (s *stubRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unused in selection tests.
func (s *stubRuntime) Restore(_ context.Context, _ *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports stopped.
func (s *stubRuntime) Reconcile(_ context.Context, identity *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// TestValidateGitMounts verifies that a Git mount is named .git and that only
// one can be writable, because one socket serves its RPCs.
func TestValidateGitMounts(t *testing.T) {
	// Validate a spec with Git mounts at the targets.
	validate := func(readOnly bool, targets ...string) error {
		spec := &forge_sandbox.SandboxSpec{
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			Entrypoint:     []string{"/bin/sh"},
			MilliCpu:       250,
			MemoryBytes:    64 << 20,
		}
		for _, target := range targets {
			spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{
				Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/worktree", Target: target, ReadOnly: readOnly,
			})
		}
		return spec.Validate()
	}

	// Check each combination.
	if err := validate(false, "/work/.git"); err != nil {
		t.Fatal(err)
	}
	if err := validate(true, "/a/.git", "/b/.git"); err != nil {
		t.Fatal(err)
	}
	if err := validate(false, "/a/.git", "/b/.git"); err == nil {
		t.Fatal("accepted two writable Git mounts")
	}
	if err := validate(true, "/a/.git", "/a/.git/"); err == nil {
		t.Fatal("accepted two Git mounts of one target")
	}
	if err := validate(false, "/work"); err == nil {
		t.Fatal("accepted a Git mount that is not named .git")
	}
}

// TestIsolationFloorNeverDowngrades verifies that requesting NATIVE_KVM on a
// host offering only bwrap and s4fs-ns fails closed with ErrIsolationFloorUnmet.
func TestIsolationFloorNeverDowngrades(t *testing.T) {
	// Register only bwrap (PROCESS_BWRAP) and s4fs-ns (LINUX_NAMESPACE).
	ctx := t.Context()
	bwrapStub := &stubRuntime{
		caps: &forge_sandbox.BackendCapabilities{
			BackendId:      forge_sandbox.BackendBwrap,
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			SupportedNetworkModes: []forge_sandbox.NetworkMode{
				forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
				forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			},
		},
	}
	s4fsStub := &stubRuntime{
		caps: &forge_sandbox.BackendCapabilities{
			BackendId:      forge_sandbox.BackendS4fsNs,
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
			SupportedNetworkModes: []forge_sandbox.NetworkMode{
				forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
				forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			},
		},
	}
	reg, err := forge_sandbox.NewRegistry(ctx, bwrapStub, s4fsStub)
	if err != nil {
		t.Fatal(err)
	}

	// Requesting NATIVE_KVM must fail closed with ErrIsolationFloorUnmet.
	kvmSpec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		Entrypoint:     []string{"/bin/true"},
		MilliCpu:       1000,
		MemoryBytes:    512 << 20,
	}
	if _, _, err := reg.Select(ctx, kvmSpec, nil, ""); !errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) {
		t.Fatalf("Select(NATIVE_KVM) err = %v, want ErrIsolationFloorUnmet", err)
	}

	// Requesting PROCESS_BWRAP picks bwrap; LINUX_NAMESPACE picks s4fs-ns.
	bwrapSpec := kvmSpec.CloneVT()
	bwrapSpec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP
	_, caps, err := reg.Select(ctx, bwrapSpec, nil, "")
	if err != nil {
		t.Fatalf("Select(PROCESS_BWRAP) err = %v", err)
	}
	if caps.GetBackendId() != forge_sandbox.BackendBwrap {
		t.Fatalf("Select(PROCESS_BWRAP) backend = %q, want %q", caps.GetBackendId(), forge_sandbox.BackendBwrap)
	}
	nsSpec := kvmSpec.CloneVT()
	nsSpec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE
	_, caps, err = reg.Select(ctx, nsSpec, nil, "")
	if err != nil {
		t.Fatalf("Select(LINUX_NAMESPACE) err = %v", err)
	}
	if caps.GetBackendId() != forge_sandbox.BackendS4fsNs {
		t.Fatalf("Select(LINUX_NAMESPACE) backend = %q, want %q", caps.GetBackendId(), forge_sandbox.BackendS4fsNs)
	}
}

// TestDevicePolicyConsent verifies that DevicePolicyGate rejects unapproved
// backends and unapproved Spaces with ErrPolicyDenied.
func TestDevicePolicyConsent(t *testing.T) {
	// Configure a policy approving only space-a and backend bwrap.
	ctx := t.Context()
	policy := &device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: "space-a", SessionIndex: 1}},
	}
	gate := forge_sandbox.NewDevicePolicyGate(func() *device_policy.DevicePolicy { return policy }, []string{forge_sandbox.BackendBwrap}, true)
	spec := &forge_sandbox.SandboxSpec{
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		Entrypoint:     []string{"/bin/true"},
		MilliCpu:       500,
		MemoryBytes:    128 << 20,
		Capabilities: &forge_sandbox.HardwareCapabilities{
			GpuCards: &s4wave_device.GraphicsCardRequest{Count: 1},
		},
	}

	// Approved Space + backend succeeds; unapproved Space or backend fails closed.
	if err := gate.CheckConsent(ctx, "space-a", forge_sandbox.BackendBwrap, spec); err != nil {
		t.Fatalf("expected consent for space-a/bwrap, got %v", err)
	}
	if err := gate.CheckConsent(ctx, "space-b", forge_sandbox.BackendBwrap, spec); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for space-b, got %v", err)
	}
	if err := gate.CheckConsent(ctx, "space-a", forge_sandbox.BackendS4fsNs, spec); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied for s4fs-ns, got %v", err)
	}

	// ResourceRequest forwards CPU, memory, backend, and GPU cards verbatim.
	req := spec.ResourceRequest(forge_sandbox.BackendBwrap)
	if req.GetMilliCpu() != 500 || req.GetMemoryBytes() != 128<<20 || req.GetBackend() != forge_sandbox.BackendBwrap || req.GetCards().GetCount() != 1 {
		t.Fatalf("unexpected ResourceRequest: %+v", req)
	}
	if spec.EffectiveNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		t.Fatalf("default network mode = %s, want NETWORK_MODE_NONE", spec.EffectiveNetworkMode())
	}
}

// TestCheckHostAccess refuses each host program and path a spec can name
// until the Worker's operator grants it, and passes a spec that names none.
func TestCheckHostAccess(t *testing.T) {
	// Build the specs that ask for host access, with the grant each needs. A
	// spec without a grant is refused by every Worker.
	type ask struct {
		backend string
		spec    *forge_sandbox.SandboxSpec
		grant   *forge_hostaccess.Policy
	}
	hostRoot := &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Host{Host: &forge_sandbox.HostRoot{HostPath: "/srv/root"}}}
	bwrap := func(conf *forge_sandbox.BwrapBackendConfig) *forge_sandbox.SandboxSpec {
		return &forge_sandbox.SandboxSpec{Root: hostRoot, Backend: &forge_sandbox.SandboxSpec_Bwrap{Bwrap: conf}}
	}
	kvm := func(conf *forge_sandbox.KvmQemuBackendConfig) *forge_sandbox.SandboxSpec {
		return &forge_sandbox.SandboxSpec{Backend: &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: conf}}
	}
	s4fs := func(conf *forge_sandbox.S4FsNsBackendConfig) *forge_sandbox.SandboxSpec {
		return &forge_sandbox.SandboxSpec{Backend: &forge_sandbox.SandboxSpec_S4FsNs{S4FsNs: conf}}
	}
	mount := func(kind forge_sandbox.MountKind, readOnly bool) *forge_sandbox.SandboxSpec {
		return &forge_sandbox.SandboxSpec{Mounts: []*forge_sandbox.Mount{{Kind: kind, Source: "/srv/a", Target: "/a", ReadOnly: readOnly}}}
	}
	read := func(paths ...string) *forge_hostaccess.Policy { return &forge_hostaccess.Policy{ReadPaths: paths} }
	write := func(paths ...string) *forge_hostaccess.Policy {
		return &forge_hostaccess.Policy{ReadPaths: []string{"/srv/root"}, WritePaths: paths}
	}
	const (
		hostBind = forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND
		unknown  = forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN
	)

	// Each spec is refused without its grant and passes with it.
	for name, a := range map[string]ask{
		"bwrap default root": {forge_sandbox.BackendBwrap, &forge_sandbox.SandboxSpec{}, read("/")},
		"host root":          {forge_sandbox.BackendBwrap, &forge_sandbox.SandboxSpec{Root: hostRoot}, read("/srv/root")},
		"read mount":         {forge_sandbox.BackendS4fsNs, mount(hostBind, true), read("/srv/a")},
		"write mount":        {forge_sandbox.BackendS4fsNs, mount(hostBind, false), write("/srv/a")},
		"mount without kind": {forge_sandbox.BackendS4fsNs, mount(unknown, false), write("/srv/a")},
		"bwrap program":      {forge_sandbox.BackendBwrap, bwrap(&forge_sandbox.BwrapBackendConfig{BwrapPath: "/tmp/bwrap"}), nil},
		"bwrap socket":       {forge_sandbox.BackendBwrap, bwrap(&forge_sandbox.BwrapBackendConfig{SpaceSocketPath: "/srv/a"}), write("/srv/a")},
		"qemu program":       {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{QemuPath: "/tmp/qemu"}), nil},
		"kernel":             {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{KernelPath: "/srv/a"}), read("/srv/a")},
		"initramfs":          {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{InitramfsPath: "/srv/a"}), read("/srv/a")},
		"disk":               {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{DiskPath: "/srv/a"}), write("/srv/a")},
		"config disk":        {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{ConfigDiskPath: "/srv/a"}), write("/srv/a")},
		"kvm bridge":         {forge_sandbox.BackendKvmQemu, kvm(&forge_sandbox.KvmQemuBackendConfig{GuestBridgeSocket: "/srv/a"}), write("/srv/a")},
		"cgroup":             {forge_sandbox.BackendS4fsNs, s4fs(&forge_sandbox.S4FsNsBackendConfig{CgroupPath: "/srv/a"}), write("/srv/a")},
		"s4fs socket":        {forge_sandbox.BackendS4fsNs, s4fs(&forge_sandbox.S4FsNsBackendConfig{SpaceSocketPath: "/srv/a"}), write("/srv/a")},
		"internet": {
			forge_sandbox.BackendKvmQemu,
			&forge_sandbox.SandboxSpec{NetworkMode: forge_sandbox.NetworkMode_NETWORK_MODE_INTERNET},
			&forge_hostaccess.Policy{Networks: []string{"host"}},
		},
		"s4fs bridge": {forge_sandbox.BackendS4fsNs, s4fs(&forge_sandbox.S4FsNsBackendConfig{GuestBridgeSocket: "/srv/a"}), write("/srv/a")},
	} {
		if err := forge_sandbox.CheckHostAccess(a.spec, a.backend, read("/srv/root")); name != "host root" && !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
			t.Errorf("%s without a grant: err = %v, want ErrPolicyDenied", name, err)
		}
		if err := forge_sandbox.CheckHostAccess(a.spec, a.backend, nil); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
			t.Errorf("%s without a policy: err = %v, want ErrPolicyDenied", name, err)
		}
		if a.grant == nil {
			continue
		}
		if err := forge_sandbox.CheckHostAccess(a.spec, a.backend, a.grant); err != nil {
			t.Errorf("%s with its grant: %v", name, err)
		}
	}

	// A spec on Space storage, tmpfs and the Worker's own cache needs no grant.
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_Unixfs{Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: "root"}}},
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "assets", Target: "/assets"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "repo/worktree", Target: "/work/.git"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_CACHE, Target: "/cache"},
		},
	}
	if err := forge_sandbox.CheckHostAccess(spec, forge_sandbox.BackendS4fsNs, nil); err != nil {
		t.Errorf("Space storage: %v", err)
	}
}

// TestSupportsPluginBuildSandbox verifies backend matching for sandboxed plugin builds.
func TestSupportsPluginBuildSandbox(t *testing.T) {
	// Accept s4fs-ns, kvm-qemu, and the explicit plugin-build-sandbox capability.
	for _, id := range []string{forge_sandbox.BackendS4fsNs, forge_sandbox.BackendKvmQemu} {
		if !forge_sandbox.IsPluginBuildSandboxBackend(id) {
			t.Fatalf("IsPluginBuildSandboxBackend(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", forge_sandbox.BackendBwrap, forge_sandbox.BackendDocker, forge_sandbox.BackendWasmVm} {
		if forge_sandbox.IsPluginBuildSandboxBackend(id) {
			t.Fatalf("IsPluginBuildSandboxBackend(%q) = true, want false", id)
		}
	}

	// Observed WorkerCapacity must carry the host-verified CapabilityPluginBuildSandbox token.
	if !forge_sandbox.SupportsPluginBuildSandbox([]string{forge_sandbox.BackendDocker, forge_sandbox.CapabilityPluginBuildSandbox}) {
		t.Fatal("expected CapabilityPluginBuildSandbox to qualify")
	}
	if forge_sandbox.SupportsPluginBuildSandbox([]string{forge_sandbox.BackendS4fsNs}) {
		t.Fatal("raw s4fs-ns without CapabilityPluginBuildSandbox must not qualify as host-ready")
	}
	if forge_sandbox.SupportsPluginBuildSandbox([]string{forge_sandbox.BackendKvmQemu}) {
		t.Fatal("raw kvm-qemu without CapabilityPluginBuildSandbox must not qualify as host-ready")
	}
	if forge_sandbox.SupportsPluginBuildSandbox([]string{forge_sandbox.BackendDocker, forge_sandbox.BackendBwrap}) {
		t.Fatal("docker and bwrap alone must not qualify for sandboxed plugin builds")
	}
	if forge_sandbox.SupportsPluginBuildSandbox(nil) {
		t.Fatal("nil backends must not qualify")
	}

	// Pre-observation declarations match real s4fs-ns or kvm-qemu backends and reject spoofed tokens.
	if !forge_sandbox.DeclaresPluginBuildSandboxBackend([]string{forge_sandbox.BackendS4fsNs}) {
		t.Fatal("expected s4fs-ns declaration to qualify")
	}
	if !forge_sandbox.DeclaresPluginBuildSandboxBackend([]string{forge_sandbox.BackendKvmQemu}) {
		t.Fatal("expected kvm-qemu declaration to qualify")
	}
	if forge_sandbox.DeclaresPluginBuildSandboxBackend([]string{forge_sandbox.BackendDocker, forge_sandbox.CapabilityPluginBuildSandbox}) {
		t.Fatal("spoofed CapabilityPluginBuildSandbox declaration must not qualify")
	}
}

// hostCheckRuntime wraps stubRuntime with a HostChecker hook for testing host readiness.
type hostCheckRuntime struct {
	*stubRuntime
	// checkErr is returned by CheckHost when non-nil.
	checkErr error
}

// CheckHost returns checkErr to simulate Linux vs non-Linux host readiness.
func (r *hostCheckRuntime) CheckHost(_ context.Context, _ *forge_sandbox.SandboxSpec) error {
	return r.checkErr
}

// TestRegistrySupportsPluginBuild checks that Registry.SupportsPluginBuild requires
// a host-ready, declared s4fs-ns or kvm-qemu backend supporting NONE and SPACE_ONLY.
func TestRegistrySupportsPluginBuild(t *testing.T) {
	// Construct runtimes for bwrap (too weak), ready s4fs-ns, and host-unavailable kvm-qemu.
	ctx := t.Context()
	bwrapRT := &stubRuntime{
		caps: &forge_sandbox.BackendCapabilities{
			BackendId:      forge_sandbox.BackendBwrap,
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
			SupportedNetworkModes: []forge_sandbox.NetworkMode{
				forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
				forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
			},
		},
	}
	s4fsReady := &hostCheckRuntime{
		stubRuntime: &stubRuntime{
			caps: &forge_sandbox.BackendCapabilities{
				BackendId:      forge_sandbox.BackendS4fsNs,
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
				SupportedNetworkModes: []forge_sandbox.NetworkMode{
					forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
					forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
				},
			},
		},
	}
	kvmUnavailable := &hostCheckRuntime{
		stubRuntime: &stubRuntime{
			caps: &forge_sandbox.BackendCapabilities{
				BackendId:      forge_sandbox.BackendKvmQemu,
				IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
				SupportedNetworkModes: []forge_sandbox.NetworkMode{
					forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
					forge_sandbox.NetworkMode_NETWORK_MODE_SPACE_ONLY,
				},
			},
		},
		checkErr: forge_sandbox.ErrBackendUnavailable,
	}

	// Verify a bwrap-only registry and a host-unavailable registry return false.
	regWeak, err := forge_sandbox.NewRegistry(ctx, bwrapRT, kvmUnavailable)
	if err != nil {
		t.Fatal(err)
	}
	if regWeak.SupportsPluginBuild(ctx, []string{forge_sandbox.BackendBwrap, forge_sandbox.BackendKvmQemu}) {
		t.Fatal("expected false when only bwrap and unavailable kvm-qemu are registered")
	}

	// Verify a ready s4fs-ns runtime returns true only when declared (or nil filter).
	regReady, err := forge_sandbox.NewRegistry(ctx, bwrapRT, s4fsReady)
	if err != nil {
		t.Fatal(err)
	}
	if !regReady.SupportsPluginBuild(ctx, []string{forge_sandbox.BackendDocker, forge_sandbox.BackendS4fsNs}) {
		t.Fatal("expected true when host-ready s4fs-ns is declared")
	}
	if regReady.SupportsPluginBuild(ctx, []string{forge_sandbox.BackendDocker}) {
		t.Fatal("expected false when s4fs-ns is not in declared backends")
	}
	if !regReady.SupportsPluginBuild(ctx, nil) {
		t.Fatal("expected true with nil declared filter")
	}
}
