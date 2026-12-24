package sandbox_kvmqemu

import (
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"testing"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestBuildLaunchPlanDBusVAAPIAndFallback verifies that gui_wayland sandboxes
// select private -display dbus + virtio-tablet/keyboard + AC97 audio + drm-dbus
// cmdline when host D-Bus VA-API/audio are available, and fall back cleanly.
func TestBuildLaunchPlanDBusVAAPIAndFallback(t *testing.T) {
	origDetect := detectDBusVAAPI
	origAudio := detectDBusAudio
	t.Cleanup(func() {
		detectDBusVAAPI = origDetect
		detectDBusAudio = origAudio
	})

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
		RenderNode:   DefaultRenderNode,
	}

	// Verify zero-copy D-Bus + VA-API + AC97 D-Bus audio launch arguments when detected.
	detectDBusVAAPI = func(node string) (string, string, bool) {
		return node, "/usr/local/bin/spacewave-vaapi-encoder", node != ""
	}
	detectDBusAudio = func() bool { return true }
	plan, err := BuildLaunchPlan(req, "/tmp/rt-dbus", caps)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(dbus): %v", err)
	}
	if plan.DBusDisplaySocket != "/tmp/rt-dbus/display-dbus.sock" {
		t.Fatalf("unexpected DBusDisplaySocket: %q", plan.DBusDisplaySocket)
	}
	joined := strings.Join(plan.Args, " ")
	for _, want := range []string{
		"-display dbus,addr=unix:path=/tmp/rt-dbus/display-dbus.sock,gl=on,audiodev=snd0",
		"-device virtio-gpu-gl-pci,xres=2560,yres=1440",
		"-device virtio-tablet-pci",
		"-device virtio-keyboard-pci",
		"-audiodev dbus,id=snd0",
		"-device AC97,audiodev=snd0",
		"SPACEWAVE_DISPLAY_MODE=drm-dbus",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in args: %s", want, joined)
		}
	}

	// Verify audio flags are omitted when audio-dbus.so is absent.
	detectDBusAudio = func() bool { return false }
	noAudioPlan, err := BuildLaunchPlan(req, "/tmp/rt-noaudio", caps)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(no-audio): %v", err)
	}
	if strings.Contains(strings.Join(noAudioPlan.Args, " "), "audiodev=snd0") {
		t.Fatalf("expected no audiodev flag when audio-dbus.so absent: %v", noAudioPlan.Args)
	}

	// Verify that a host with a usable render node gives the guest a plain
	// display when the operator does not grant the node.
	ungranted := caps
	ungranted.RenderNode = ""
	plainPlan, err := BuildLaunchPlan(req, "/tmp/rt-ungranted", ungranted)
	if err != nil {
		t.Fatalf("BuildLaunchPlan(ungranted): %v", err)
	}
	plain := strings.Join(plainPlan.Args, " ")
	if plainPlan.DBusRenderNode != "" || plainPlan.DBusDisplaySocket != "" ||
		strings.Contains(plain, "renderD128") || strings.Contains(plain, "gl=on") || strings.Contains(plain, "virtio-gpu-gl-pci") {
		t.Fatalf("ungranted render node is used: %s", plain)
	}
	if !strings.Contains(plain, "-display none") || !strings.Contains(plain, "-device virtio-gpu-pci") {
		t.Fatalf("ungranted plan lacks the plain display: %s", plain)
	}

	// Verify clean fallback when D-Bus VA-API is unavailable.
	detectDBusVAAPI = func(string) (string, string, bool) { return "", "", false }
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

// TestDBusAudioPCMAndScrollHelpers checks PCM normalization, chunk splitting,
// silence detection, and fractional scroll tick accumulation.
func TestDBusAudioPCMAndScrollHelpers(t *testing.T) {
	// Native s16le passes through unchanged in a fresh buffer.
	raw := []byte{0x34, 0x12, 0xfe, 0xff}
	s16 := normalizePCMToS16LE(audioStreamFormat{freq: 48000, channels: 2, bits: 16, isSigned: true}, raw)
	if len(s16) != 4 || s16[0] != 0x34 || s16[1] != 0x12 {
		t.Fatalf("unexpected s16le output: %x", s16)
	}
	if isPCMAllZero(s16) || !isPCMAllZero(make([]byte, 16)) {
		t.Fatal("unexpected isPCMAllZero result")
	}

	// Float32 stereo converts to s16le clamped to [-32767, 32767].
	f32 := make([]byte, 8)
	binary.LittleEndian.PutUint32(f32[0:4], math.Float32bits(0.5))
	binary.LittleEndian.PutUint32(f32[4:8], math.Float32bits(-1.5))
	conv := normalizePCMToS16LE(audioStreamFormat{freq: 48000, channels: 2, bits: 32, isFloat: true}, f32)
	if got0 := int16(binary.LittleEndian.Uint16(conv[0:2])); got0 < 16380 || got0 > 16385 {
		t.Fatalf("unexpected f32 +0.5 sample: %d", got0)
	}
	if got1 := int16(binary.LittleEndian.Uint16(conv[2:4])); got1 != -32768 {
		t.Fatalf("unexpected f32 -1.5 clamped sample: %d", got1)
	}

	// Large PCM splits into frame-aligned chunks <= maxAudioChunkBytes.
	chunks := splitAudioChunks(make([]byte, maxAudioChunkBytes*2+100), 2)
	if len(chunks) != 3 || len(chunks[0]) != maxAudioChunkBytes || len(chunks[2]) != 100 {
		t.Fatalf("unexpected chunk split lengths: %d", len(chunks))
	}

	// Scroll accumulator accumulates small trackpad deltas, resets on reversal,
	// and caps giant bursts.
	var acc float64
	if ticks := accumulateScrollTicks(&acc, 16); ticks != 0 {
		t.Fatalf("expected 0 ticks for 16 px, got %d", ticks)
	}
	if ticks := accumulateScrollTicks(&acc, 20); ticks != 1 {
		t.Fatalf("expected 1 tick at 36 px, got %d", ticks)
	}
	if ticks := accumulateScrollTicks(&acc, -32); ticks != -1 {
		t.Fatalf("expected immediate -1 tick on direction reversal, got %d", ticks)
	}
	if ticks := accumulateScrollTicks(&acc, 5000); ticks != maxScrollTicksPerCall {
		t.Fatalf("expected capped %d ticks, got %d", maxScrollTicksPerCall, ticks)
	}
}
