package sandbox_kvmqemu

import (
	"slices"
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestBuildLaunchPlanDBusVAAPIAndFallback verifies that gui_wayland sandboxes
// select private -display dbus + virtio-tablet/keyboard + drm-dbus cmdline when
// host D-Bus VA-API is available, and fall back cleanly when absent.
func TestBuildLaunchPlanDBusVAAPIAndFallback(t *testing.T) {
	origDetect := detectDBusVAAPI
	t.Cleanup(func() { detectDBusVAAPI = origDetect })

	req := &forge_sandbox.StartRequest{
		RuntimeID: "sandbox-kde-test",
		SpaceID:   "space-1",
		Spec: &forge_sandbox.SandboxSpec{
			Root: &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_OsRelease{
					OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/release/1"},
				},
			},
			IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			Entrypoint:     []string{"/init"},
			MilliCpu:       4000,
			MemoryBytes:    2 << 30,
			Capabilities: &forge_sandbox.HardwareCapabilities{
				GuiWayland: true,
			},
			NetworkMode: forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Backend: &forge_sandbox.SandboxSpec_KvmQemu{
				KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
					KernelPath: "/boot/bzImage",
				},
			},
		},
	}
	caps := HostCapabilities{
		QemuPath:     "/usr/bin/qemu-system-x86_64",
		KVMAvailable: true,
	}

	// Verify zero-copy D-Bus + VA-API launch arguments when detected.
	detectDBusVAAPI = func() (string, string, bool) {
		return "/dev/dri/renderD128", "/usr/local/bin/spacewave-vaapi-encoder", true
	}
	plan, err := BuildLaunchPlan(req, "/tmp/rt-dbus", caps)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(dbus): %v", err)
	}
	if plan.DBusDisplaySocket != "/tmp/rt-dbus/display-dbus.sock" {
		t.Fatalf("unexpected DBusDisplaySocket: %q", plan.DBusDisplaySocket)
	}
	joined := strings.Join(plan.Args, " ")
	for _, want := range []string{
		"-display dbus,addr=unix:path=/tmp/rt-dbus/display-dbus.sock,gl=on",
		"-device virtio-gpu-gl-pci,xres=2560,yres=1440",
		"-device virtio-tablet-pci",
		"-device virtio-keyboard-pci",
		"SPACEWAVE_DISPLAY_MODE=drm-dbus",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in args: %s", want, joined)
		}
	}

	// Verify clean fallback when D-Bus VA-API is unavailable.
	detectDBusVAAPI = func() (string, string, bool) { return "", "", false }
	fbPlan, err := BuildLaunchPlan(req, "/tmp/rt-fb", caps)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(fallback): %v", err)
	}
	if fbPlan.DBusDisplaySocket != "" {
		t.Fatalf("expected empty DBusDisplaySocket on fallback, got %q", fbPlan.DBusDisplaySocket)
	}
	if slices.Contains(fbPlan.Args, "virtio-tablet-pci") {
		t.Fatalf("fallback plan should not attach D-Bus-only virtio-tablet-pci: %v", fbPlan.Args)
	}
}
