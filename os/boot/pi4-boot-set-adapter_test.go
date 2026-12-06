package boot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPi4BootSetAdapterLifecycle verifies that Pi4BootSetAdapter stages a trial
// boot set via tryboot.txt without altering config.txt, rolls back cleanly, and
// promotes trial to active on acceptance.
func TestPi4BootSetAdapterLifecycle(t *testing.T) {
	// Seed a simulated Raspberry Pi 4 FAT32 boot partition with config.txt and active/.
	ctx := context.Background()
	bootMount := t.TempDir()
	origConfig := "arm_64bit=1\nenable_uart=1\nos_prefix=active/\n"
	if err := os.WriteFile(filepath.Join(bootMount, pi4ConfigFile), []byte(origConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bootMount, pi4ActiveDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, pi4ActiveDir, "Image"), []byte("pi4-kernel-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !IsPi4BootPartition(bootMount) {
		t.Fatal("expected IsPi4BootPartition to detect config.txt")
	}

	// Stage a changed v2 boot set and confirm tryboot.txt points to trial/ while config.txt stays untouched.
	v1 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/Image":           []byte("pi4-kernel-v1"),
		"boot-set/rootfs.cpio.lz4": []byte("initrd-v1"),
	})
	v2 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/Image":           []byte("pi4-kernel-v2"),
		"boot-set/rootfs.cpio.lz4": []byte("initrd-v2"),
	})
	adapter, err := NewPi4BootSetAdapter(bootMount)
	if err != nil {
		t.Fatal(err)
	}
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected changed Pi 4 boot set staged, got staged=%v err=%v", staged, err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(bootMount, pi4ConfigFile))
	if err != nil || string(gotCfg) != origConfig {
		t.Fatalf("config.txt must remain untouched during stage: got %q err=%v", string(gotCfg), err)
	}
	gotTryboot, err := os.ReadFile(filepath.Join(bootMount, pi4TrybootFile))
	if err != nil || !strings.Contains(string(gotTryboot), "os_prefix=trial/") || !strings.Contains(string(gotTryboot), "arm_64bit=1") {
		t.Fatalf("unexpected tryboot.txt: %q err=%v", string(gotTryboot), err)
	}
	gotTrialKernel, err := os.ReadFile(filepath.Join(bootMount, pi4TrialDir, "Image"))
	if err != nil || string(gotTrialKernel) != "pi4-kernel-v2" {
		t.Fatalf("expected trial/Image pi4-kernel-v2, got %q err=%v", string(gotTrialKernel), err)
	}

	// Roll back the trial and verify tryboot.txt and trial/ are removed while active/ remains.
	if err := adapter.RollbackBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, pi4TrybootFile)); !os.IsNotExist(err) {
		t.Fatalf("expected tryboot.txt removed on rollback, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, pi4TrialDir)); !os.IsNotExist(err) {
		t.Fatalf("expected trial/ removed on rollback, got %v", err)
	}
	gotActive, err := os.ReadFile(filepath.Join(bootMount, pi4ActiveDir, "Image"))
	if err != nil || string(gotActive) != "pi4-kernel-v1" {
		t.Fatalf("expected active/Image intact after rollback, got %q err=%v", string(gotActive), err)
	}

	// Re-stage v2 and accept it, verifying promotion to active/, prev/ backup, and tryboot.txt removal.
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected re-stage to succeed, got staged=%v err=%v", staged, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	gotPromoted, err := os.ReadFile(filepath.Join(bootMount, pi4ActiveDir, "Image"))
	if err != nil || string(gotPromoted) != "pi4-kernel-v2" {
		t.Fatalf("expected active/Image promoted to pi4-kernel-v2, got %q err=%v", string(gotPromoted), err)
	}
	gotPrev, err := os.ReadFile(filepath.Join(bootMount, pi4PrevDir, "Image"))
	if err != nil || string(gotPrev) != "pi4-kernel-v1" {
		t.Fatalf("expected prev/Image backed up as pi4-kernel-v1, got %q err=%v", string(gotPrev), err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, pi4TrybootFile)); !os.IsNotExist(err) {
		t.Fatalf("expected tryboot.txt removed on accept, got %v", err)
	}
	finalCfg, err := os.ReadFile(filepath.Join(bootMount, pi4ConfigFile))
	if err != nil || !strings.Contains(string(finalCfg), "os_prefix=active/") {
		t.Fatalf("expected config.txt to reference active/, got %q err=%v", string(finalCfg), err)
	}
}
