package boot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPi4BootSetAdapterLifecycle verifies that Pi4BootSetAdapter stages into
// immutable bs-<id> slots via tryboot.txt without altering config.txt or the
// active slot, rolls back cleanly, and promotes atomically via config.txt while
// preserving the prior active slot intact on disk across multiple updates.
func TestPi4BootSetAdapterLifecycle(t *testing.T) {
	// Seed a simulated Raspberry Pi 4 FAT32 boot partition with config.txt and legacy active/.
	ctx := context.Background()
	bootMount := t.TempDir()
	origConfig := "arm_64bit=1\nenable_uart=1\nos_prefix=active/\n"
	if err := os.WriteFile(filepath.Join(bootMount, pi4ConfigFile), []byte(origConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bootMount, bootSetLegacyActiveDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootMount, bootSetLegacyActiveDir, "Image"), []byte("pi4-kernel-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !IsPi4BootPartition(bootMount) {
		t.Fatal("expected IsPi4BootPartition to detect config.txt")
	}

	// Stage a changed v2 boot set and confirm tryboot.txt points to immutable bs-* while config.txt stays untouched.
	v1 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/Image":           []byte("pi4-kernel-v1"),
		"boot-set/rootfs.cpio.lz4": []byte("initrd-v1"),
	})
	v2 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/Image":           []byte("pi4-kernel-v2"),
		"boot-set/rootfs.cpio.lz4": []byte("initrd-v2"),
	})
	v3 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/Image":           []byte("pi4-kernel-v3"),
		"boot-set/rootfs.cpio.lz4": []byte("initrd-v3"),
	})
	adapter, err := NewPi4BootSetAdapter(bootMount)
	if err != nil {
		t.Fatal(err)
	}
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected changed Pi 4 boot set staged, got staged=%v err=%v", staged, err)
	}
	slotV2, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(slotV2) {
		t.Fatalf("TrialSlot=%q want immutable bs-* err=%v", slotV2, err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(bootMount, pi4ConfigFile))
	if err != nil || string(gotCfg) != origConfig {
		t.Fatalf("config.txt must remain untouched during stage: got %q err=%v", string(gotCfg), err)
	}
	gotTryboot, err := os.ReadFile(filepath.Join(bootMount, pi4TrybootFile))
	if err != nil || !strings.Contains(string(gotTryboot), "os_prefix="+slotV2+"/") || !strings.Contains(string(gotTryboot), "arm_64bit=1") {
		t.Fatalf("unexpected tryboot.txt: %q err=%v", string(gotTryboot), err)
	}
	gotTrialKernel, err := os.ReadFile(filepath.Join(bootMount, slotV2, "Image"))
	if err != nil || string(gotTrialKernel) != "pi4-kernel-v2" {
		t.Fatalf("expected %s/Image pi4-kernel-v2, got %q err=%v", slotV2, string(gotTrialKernel), err)
	}

	// Roll back the trial and verify tryboot.txt and slotV2 are removed while legacy active/ remains.
	if err := adapter.RollbackBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, pi4TrybootFile)); !os.IsNotExist(err) {
		t.Fatalf("expected tryboot.txt removed on rollback, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, slotV2)); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed on rollback, got %v", slotV2, err)
	}
	gotActive, err := os.ReadFile(filepath.Join(bootMount, bootSetLegacyActiveDir, "Image"))
	if err != nil || string(gotActive) != "pi4-kernel-v1" {
		t.Fatalf("expected active/Image intact after rollback, got %q err=%v", string(gotActive), err)
	}

	// Re-stage v2 and accept: config.txt atomically switches to os_prefix=<slotV2>/,
	// tryboot.txt is removed, and legacy active/ stays preserved.
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected re-stage to succeed, got staged=%v err=%v", staged, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if slot, err := adapter.ActiveSlot(); err != nil || slot != slotV2 {
		t.Fatalf("ActiveSlot=%q want %q err=%v", slot, slotV2, err)
	}
	gotPromoted, err := os.ReadFile(filepath.Join(bootMount, slotV2, "Image"))
	if err != nil || string(gotPromoted) != "pi4-kernel-v2" {
		t.Fatalf("expected %s/Image promoted to pi4-kernel-v2, got %q err=%v", slotV2, string(gotPromoted), err)
	}
	gotLegacy, err := os.ReadFile(filepath.Join(bootMount, bootSetLegacyActiveDir, "Image"))
	if err != nil || string(gotLegacy) != "pi4-kernel-v1" {
		t.Fatalf("expected legacy active/Image preserved as pi4-kernel-v1, got %q err=%v", string(gotLegacy), err)
	}
	if _, err := os.Stat(filepath.Join(bootMount, pi4TrybootFile)); !os.IsNotExist(err) {
		t.Fatalf("expected tryboot.txt removed on accept, got %v", err)
	}
	finalCfg, err := os.ReadFile(filepath.Join(bootMount, pi4ConfigFile))
	if err != nil || !strings.Contains(string(finalCfg), "os_prefix="+slotV2+"/") {
		t.Fatalf("expected config.txt to reference %s/, got %q err=%v", slotV2, string(finalCfg), err)
	}

	// Stage v3 into a fresh immutable slot and accept: config.txt flips to slotV3
	// while slotV2 (v2) remains completely intact on disk.
	if staged, err := StageBootSetIfChanged(ctx, v2, v3, adapter); err != nil || !staged {
		t.Fatalf("expected v3 staged, got staged=%v err=%v", staged, err)
	}
	slotV3, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(slotV3) || slotV3 == slotV2 {
		t.Fatalf("TrialSlot v3=%q (slotV2=%q) err=%v", slotV3, slotV2, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if slot, err := adapter.ActiveSlot(); err != nil || slot != slotV3 {
		t.Fatalf("ActiveSlot=%q want %q err=%v", slot, slotV3, err)
	}
	if got, err := os.ReadFile(filepath.Join(bootMount, slotV3, "Image")); err != nil || string(got) != "pi4-kernel-v3" {
		t.Fatalf("expected %s/Image pi4-kernel-v3, got %q err=%v", slotV3, string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(bootMount, slotV2, "Image")); err != nil || string(got) != "pi4-kernel-v2" {
		t.Fatalf("expected previous %s/Image preserved as pi4-kernel-v2, got %q err=%v", slotV2, string(got), err)
	}
}

// TestPi4ConfigSectionFilters verifies F5: config.txt containing trailing
// non-Pi4B conditional sections such as [cm4], [pi5], or [none] gets an [all]
// header emitted before os_prefix=, preserves non-Pi4B sections intact, and
// parsePi4OSPrefix agrees with Pi 4B firmware evaluation.
func TestPi4ConfigSectionFilters(t *testing.T) {
	// Independent Pi 4B GPU firmware config evaluator: applies only [all] and [pi4].
	evalPi4BFirmware := func(cfg string) string {
		sec := "[all]"
		prefix := ""
		for line := range strings.SplitSeq(cfg, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
				sec = strings.ToLower(trimmed)
				continue
			}
			if sec != "[all]" && sec != "[pi4]" {
				continue
			}
			if rest, ok := strings.CutPrefix(trimmed, "os_prefix="); ok {
				prefix = strings.TrimRight(strings.TrimSpace(rest), "/")
			}
		}
		return prefix
	}

	// Trailing [cm4] and [pi5] sections (including a [pi5]-only os_prefix) must
	// not hide the emitted os_prefix from Pi 4B firmware, and [pi5] stays intact.
	orig := strings.Join([]string{
		"arm_64bit=1",
		"[pi4]",
		"os_prefix=active/",
		"max_framebuffers=2",
		"[cm4]",
		"otg_mode=1",
		"[pi5]",
		"os_prefix=pi5-only/",
		"[none]",
		"os_prefix=ignored/",
		"",
	}, "\n")
	if got, ok := parsePi4OSPrefix(orig); !ok || got != "active" {
		t.Fatalf("parsePi4OSPrefix(orig) = %q, %v; want active, true", got, ok)
	}

	const slotID = "bs-0123456789abcdef"
	rewritten := withPi4OSPrefix(orig, slotID+"/")
	if !strings.Contains(rewritten, "\n[all]\nos_prefix="+slotID+"/\n") {
		t.Fatalf("expected [all] emitted before os_prefix=, got:\n%s", rewritten)
	}
	if !strings.Contains(rewritten, "[pi5]\nos_prefix=pi5-only/\n") {
		t.Fatalf("non-Pi4B [pi5] section was unexpectedly stripped:\n%s", rewritten)
	}
	if fw := evalPi4BFirmware(rewritten); fw != slotID {
		t.Fatalf("Pi 4B firmware evaluated os_prefix=%q, want %q\n%s", fw, slotID, rewritten)
	}
	if parsed, ok := parsePi4OSPrefix(rewritten); !ok || parsed != slotID {
		t.Fatalf("parsePi4OSPrefix(rewritten) = %q, %v; want %q, true", parsed, ok, slotID)
	}

	// End-to-end through Pi4BootSetAdapter: tryboot.txt and promoted config.txt
	// both evaluate to the staged immutable slot under Pi 4B firmware rules.
	ctx := context.Background()
	bootMount := t.TempDir()
	if err := os.WriteFile(filepath.Join(bootMount, pi4ConfigFile), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bootMount, "active"), 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("v1")})
	v2 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("v2")})
	adapter, err := NewPi4BootSetAdapter(bootMount)
	if err != nil {
		t.Fatal(err)
	}
	if staged, err := StageBootSetIfChangedForRoot(ctx, v1, v2, "root-v2", adapter); err != nil || !staged {
		t.Fatalf("StageBootSetIfChangedForRoot: staged=%v err=%v", staged, err)
	}
	gotTrial, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(gotTrial) {
		t.Fatalf("TrialSlot=%q err=%v", gotTrial, err)
	}
	tryBytes, err := os.ReadFile(filepath.Join(bootMount, pi4TrybootFile))
	if err != nil || evalPi4BFirmware(string(tryBytes)) != gotTrial {
		t.Fatalf("Pi 4B firmware tryboot.txt=%q want %q err=%v", evalPi4BFirmware(string(tryBytes)), gotTrial, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatalf("AcceptBootSet: %v", err)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(bootMount, pi4ConfigFile))
	if err != nil || evalPi4BFirmware(string(cfgBytes)) != gotTrial {
		t.Fatalf("Pi 4B firmware config.txt=%q want %q err=%v", evalPi4BFirmware(string(cfgBytes)), gotTrial, err)
	}

	// F4: Explicit empty os_prefix= in config.txt (valid Pi firmware syntax
	// selecting the FAT32 root) must return ("", nil) rather than ErrBootSetAmbiguous.
	emptyPrefixMount := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyPrefixMount, pi4ConfigFile), []byte("arm_64bit=1\nos_prefix=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyAdapter, err := NewPi4BootSetAdapter(emptyPrefixMount)
	if err != nil {
		t.Fatal(err)
	}
	if act, err := emptyAdapter.ActiveSlot(); err != nil || act != "" {
		t.Fatalf("explicit empty os_prefix= ActiveSlot()=%q err=%v; want \"\", nil", act, err)
	}
	if staged, err := StageBootSetIfChangedForRoot(ctx, v1, v2, "root-v2", emptyAdapter); err != nil || !staged {
		t.Fatalf("stage from explicit empty os_prefix=: staged=%v err=%v", staged, err)
	}
	if err := emptyAdapter.AcceptBootSet(ctx); err != nil {
		t.Fatalf("accept from explicit empty os_prefix=: %v", err)
	}
}
