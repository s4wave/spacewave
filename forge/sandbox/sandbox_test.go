package forge_sandbox_test

import (
	"context"
	"errors"
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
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
