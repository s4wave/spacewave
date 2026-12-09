package os_qemu_test

import (
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_qemu "github.com/s4wave/spacewave/os/qemu"
)

// TestBuildStartRequest verifies standalone os/qemu console options fold onto
// a valid kvm-qemu SandboxSpec with ISOLATION_FLOOR_NATIVE_KVM and NET_NONE.
func TestBuildStartRequest(t *testing.T) {
	req, err := os_qemu.BuildStartRequest(&os_qemu.ConsoleOptions{
		KernelPath:    "/boot/bzImage",
		InitramfsPath: "/boot/rootfs.cpio.lz4",
		DiskPath:      "/var/lib/disk.img",
		Accel:         "kvm",
	})
	if err != nil {
		t.Fatalf("BuildStartRequest: %v", err)
	}
	if err := req.Spec.Validate(); err != nil {
		t.Fatalf("Spec.Validate: %v", err)
	}
	if req.Spec.PinnedBackendID() != forge_sandbox.BackendKvmQemu {
		t.Fatalf("PinnedBackendID = %q, want %q", req.Spec.PinnedBackendID(), forge_sandbox.BackendKvmQemu)
	}
	if req.Spec.GetIsolationFloor() != forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM {
		t.Fatalf("IsolationFloor = %s, want NATIVE_KVM", req.Spec.GetIsolationFloor().String())
	}
	if req.Spec.EffectiveNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		t.Fatalf("NetworkMode = %s, want NETWORK_MODE_NONE", req.Spec.EffectiveNetworkMode().String())
	}
}
