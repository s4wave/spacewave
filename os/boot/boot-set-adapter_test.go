package boot

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// makeTestImageHandle builds a read-only FSHandle from a map of tar paths.
func makeTestImageHandle(t *testing.T, files map[string][]byte) *unixfs.FSHandle {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
			ModTime:  time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := unixfs.NewFSHandle(cur)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Release)
	return h
}

// TestStageBootSetIfChanged verifies that unchanged or absent /boot-set trees
// skip staging, while changed trees stage into immutable bs-<id> slots with
// durable active-slot / trial-slot selectors, support repeated multi-updates
// starting from untagged legacy active/ or untagged slot-a/, preserve untagged
// directories untouched, retain the immediate previous slot, and safely retire
// third-generation proven Spacewave bs-* slots.
func TestStageBootSetIfChanged(t *testing.T) {
	// Prepare image handles: no boot-set, v1, v2, v3, and v4.
	ctx := context.Background()
	noBoot := makeTestImageHandle(t, map[string][]byte{"workload": []byte("init")})
	v1 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v1"),
		"boot-set/initrd":  []byte("initrd-v1"),
	})
	v2 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v2"),
		"boot-set/initrd":  []byte("initrd-v1"),
	})
	v3 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v3"),
		"boot-set/initrd":  []byte("initrd-v3"),
	})
	v4 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v4"),
		"boot-set/initrd":  []byte("initrd-v4"),
	})
	baseDir := t.TempDir()
	adapter, err := NewDirectoryBootSetAdapter(baseDir)
	if err != nil {
		t.Fatal(err)
	}

	// Absent or identical /boot-set skips staging.
	if staged, err := StageBootSetIfChanged(ctx, v1, noBoot, adapter); err != nil || staged {
		t.Fatalf("expected absent boot-set skipped, got staged=%v err=%v", staged, err)
	}
	if staged, err := StageBootSetIfChanged(ctx, v1, v1, adapter); err != nil || staged {
		t.Fatalf("expected identical boot-set skipped, got staged=%v err=%v", staged, err)
	}

	// Start from an untagged initial slot-a (F4 regression): staging v2 writes
	// an immutable bs-<id> slot without touching slot-a, and rollback removes
	// trial-slot and retires bs-<id> via trash-*.
	if err := os.MkdirAll(filepath.Join(baseDir, "slot-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "slot-a", "bzImage"), []byte("kernel-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, bootSetSelectorFile), []byte("slot-a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected changed boot-set staged, got staged=%v err=%v", staged, err)
	}
	untaggedSlot, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(untaggedSlot) {
		t.Fatalf("TrialSlot=%q want immutable bs-* err=%v", untaggedSlot, err)
	}
	if got, err := os.ReadFile(filepath.Join(baseDir, untaggedSlot, "bzImage")); err != nil || string(got) != "kernel-v2" {
		t.Fatalf("expected staged %s/bzImage kernel-v2, got %q err=%v", untaggedSlot, string(got), err)
	}
	if err := adapter.RollbackBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if slot, err := adapter.TrialSlot(); err != nil || slot != "" {
		t.Fatalf("expected empty TrialSlot after rollback, got %q err=%v", slot, err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, untaggedSlot)); !os.IsNotExist(err) {
		t.Fatalf("expected %s retired on rollback, got %v", untaggedSlot, err)
	}
	if got, err := os.ReadFile(filepath.Join(baseDir, "slot-a", "bzImage")); err != nil || string(got) != "kernel-v1" {
		t.Fatalf("untagged initial slot-a was modified on rollback: %q err=%v", string(got), err)
	}

	// Update 1 (v1 -> v2 with provenance): verify hashLocalBootSetTree == hashBootSetTree
	// and accept into immutable slotV2 while preserving untagged slot-a untouched.
	const rootV2 = "test-root-v2"
	if staged, err := StageBootSetIfChangedForRoot(ctx, v1, v2, rootV2, adapter); err != nil || !staged {
		t.Fatalf("expected provenance-tagged v2 staged, got staged=%v err=%v", staged, err)
	}
	slotV2, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(slotV2) {
		t.Fatalf("TrialSlot v2=%q err=%v", slotV2, err)
	}
	v2Boot, err := v2.Lookup(ctx, BootSetDir)
	if err != nil {
		t.Fatal(err)
	}
	defer v2Boot.Release()
	wantSum, err := hashBootSetTree(ctx, v2Boot)
	if err != nil {
		t.Fatal(err)
	}
	gotSum, err := hashLocalBootSetTree(filepath.Join(baseDir, slotV2))
	if err != nil || gotSum != wantSum {
		t.Fatalf("hashLocalBootSetTree=%x want %x err=%v", gotSum, wantSum, err)
	}
	meta, err := readBootSetProvenance(filepath.Join(baseDir, slotV2))
	if err != nil || meta.Root != rootV2 || meta.TreeSHA256 != wantSum {
		t.Fatalf("readBootSetProvenance=%+v err=%v", meta, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatalf("AcceptBootSet v2: %v", err)
	}
	if slot, err := adapter.ActiveSlot(); err != nil || slot != slotV2 {
		t.Fatalf("ActiveSlot=%q want %q err=%v", slot, slotV2, err)
	}

	// Update 2 (v2 -> v3) and Update 3 (v3 -> v4) from untagged initial slot-a:
	// repeated updates succeed without bricking, untagged slot-a is NEVER deleted,
	// immediate previous slotV3 stays preserved, and third-gen slotV2 is retired.
	if staged, err := StageBootSetIfChangedForRoot(ctx, v2, v3, "test-root-v3", adapter); err != nil || !staged {
		t.Fatalf("expected v3 staged, got staged=%v err=%v", staged, err)
	}
	slotV3, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(slotV3) || slotV3 == slotV2 {
		t.Fatalf("TrialSlot v3=%q (slotV2=%q) err=%v", slotV3, slotV2, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatalf("AcceptBootSet v3: %v", err)
	}
	if staged, err := StageBootSetIfChangedForRoot(ctx, v3, v4, "test-root-v4", adapter); err != nil || !staged {
		t.Fatalf("expected v4 staged, got staged=%v err=%v", staged, err)
	}
	slotV4, err := adapter.TrialSlot()
	if err != nil || !isImmutableSlot(slotV4) || slotV4 == slotV3 {
		t.Fatalf("TrialSlot v4=%q err=%v", slotV4, err)
	}
	if err := adapter.AcceptBootSet(ctx); err != nil {
		t.Fatalf("AcceptBootSet v4: %v", err)
	}
	if slot, err := adapter.ActiveSlot(); err != nil || slot != slotV4 {
		t.Fatalf("ActiveSlot=%q want %q err=%v", slot, slotV4, err)
	}
	if got, err := os.ReadFile(filepath.Join(baseDir, slotV4, "bzImage")); err != nil || string(got) != "kernel-v4" {
		t.Fatalf("active %s/bzImage=%q err=%v", slotV4, string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(baseDir, slotV3, "bzImage")); err != nil || string(got) != "kernel-v3" {
		t.Fatalf("backup %s/bzImage=%q err=%v", slotV3, string(got), err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, slotV2)); !os.IsNotExist(err) {
		t.Fatalf("expected third-gen proven slot %s retired, got %v", slotV2, err)
	}
	if got, err := os.ReadFile(filepath.Join(baseDir, "slot-a", "bzImage")); err != nil || string(got) != "kernel-v1" {
		t.Fatalf("untagged initial slot-a was unexpectedly deleted or modified: %q err=%v", string(got), err)
	}
}

// TestBootSetInterruptedWritesAndRenames verifies the firmware-bootable
// invariant across interrupted writes, crash mid-cleanup (trash-* and partial
// bs-*), interrupted AcceptBootSet, interrupted RollbackBootSet, malformed
// selectors, and ShouldTrybootRebootDir for both DirectoryBootSetAdapter and
// Pi4BootSetAdapter.
func TestBootSetInterruptedWritesAndRenames(t *testing.T) {
	// Prepare four distinct boot-set trees (v1, v2, v3, v4).
	v1 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("kernel-v1")})
	v2 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("kernel-v2")})
	v3 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("kernel-v3")})
	v4 := makeTestImageHandle(t, map[string][]byte{"boot-set/Image": []byte("kernel-v4")})

	for _, layout := range []string{"directory", "pi4"} {
		t.Run(layout, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			if layout == "pi4" {
				if err := os.WriteFile(filepath.Join(dir, pi4ConfigFile), []byte("arm_64bit=1\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			newAdapter := func() slotBootSetAdapter {
				t.Helper()
				a, err := selectSlotBootSetAdapter(dir)
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			assertBootable := func(step, wantSlot, wantKernel string) {
				// Active selector must ALWAYS point to a complete intact slot.
				t.Helper()
				a := newAdapter()
				gotSlot, err := a.activeSlotName()
				if err != nil || gotSlot != wantSlot {
					t.Fatalf("%s activeSlot=%q want %q err=%v", step, gotSlot, wantSlot, err)
				}
				got, err := os.ReadFile(filepath.Join(dir, gotSlot, "Image"))
				if err != nil || string(got) != wantKernel {
					t.Fatalf("%s %s/Image=%q want %q err=%v", step, gotSlot, string(got), wantKernel, err)
				}
			}

			// Seed accepted v1 and v2 so slotV2 is active and slotV1 is preserved backup.
			a := newAdapter()
			if staged, err := StageBootSetIfChangedForRoot(ctx, nil, v1, "root-v1", a); err != nil || !staged {
				t.Fatalf("stage v1: staged=%v err=%v", staged, err)
			}
			slotV1, err := a.trialSlotName()
			if err != nil {
				t.Fatal(err)
			}
			if ShouldTrybootRebootDir(dir) {
				t.Fatal("ShouldTrybootRebootDir must be false when SPACEWAVE_OS_BOOT_SET_SELECTOR is default off")
			}
			t.Setenv(BootSetSelectorEnv, "1")
			if want := layout == "pi4"; ShouldTrybootRebootDir(dir) != want {
				t.Fatalf("ShouldTrybootRebootDir=%v want %v", !want, want)
			}
			if err := a.AcceptBootSet(ctx); err != nil {
				t.Fatalf("accept v1: %v", err)
			}
			if ShouldTrybootRebootDir(dir) {
				t.Fatal("ShouldTrybootRebootDir must be false after AcceptBootSet removes tryboot.txt")
			}
			assertBootable("after v1 accept", slotV1, "kernel-v1")

			if staged, err := StageBootSetIfChangedForRoot(ctx, v1, v2, "root-v2", a); err != nil || !staged {
				t.Fatalf("stage v2: staged=%v err=%v", staged, err)
			}
			slotV2, err := a.trialSlotName()
			if err != nil {
				t.Fatal(err)
			}
			if err := a.AcceptBootSet(ctx); err != nil {
				t.Fatalf("accept v2: %v", err)
			}
			assertBootable("after v2 accept", slotV2, "kernel-v2")

			// 1. Interrupted write (cancelled context during StageBootSet) when
			// an existing trial selector is already present (F1 regression):
			// the existing trial selector is NOT pre-deleted before staging
			// completes, and active slotV2 + backup slotV1 stay intact.
			if staged, err := StageBootSetIfChangedForRoot(ctx, v2, v3, "root-v3", a); err != nil || !staged {
				t.Fatalf("pre-stage v3 for F1 check: staged=%v err=%v", staged, err)
			}
			slotV3Pre, err := a.trialSlotName()
			if err != nil || !isImmutableSlot(slotV3Pre) {
				t.Fatalf("pre-stage TrialSlot=%q err=%v", slotV3Pre, err)
			}
			cancelledCtx, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := StageBootSetIfChangedForRoot(cancelledCtx, v2, v4, "root-v4", a); err == nil {
				t.Fatal("expected cancelled context to abort StageBootSet")
			}
			assertBootable("after interrupted write", slotV2, "kernel-v2")
			if got, err := os.ReadFile(filepath.Join(dir, slotV1, "Image")); err != nil || string(got) != "kernel-v1" {
				t.Fatalf("interrupted write damaged backup %s: got=%q err=%v", slotV1, string(got), err)
			}
			if ts, err := a.trialSlotName(); err != nil || ts != slotV3Pre {
				t.Fatalf("F1 interrupted write deleted prior trial selector: got %q want %q err=%v", ts, slotV3Pre, err)
			}
			if err := a.RollbackBootSet(ctx); err != nil {
				t.Fatalf("clean up pre-staged v3: %v", err)
			}

			// 2. F1 crash during cleanup: simulate leftover stage-* temp dir,
			// half-deleted trash-* dir, AND a partial half-deleted non-active
			// slotV1 (missing provenance); staging v3 MUST succeed cleanly and
			// clean up stage-* and trash-* without bricking future updates!
			for _, scratch := range []string{"stage-cut-1", "trash-half-deleted"} {
				p := filepath.Join(dir, scratch)
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "partial"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(filepath.Join(dir, slotV1, bootSetMetaFile)); err != nil {
				t.Fatal(err)
			}
			assertBootable("after crash mid-cleanup", slotV2, "kernel-v2")
			if staged, err := StageBootSetIfChangedForRoot(ctx, v2, v3, "root-v3", a); err != nil || !staged {
				t.Fatalf("stage v3 after cleanup crash failed: staged=%v err=%v", staged, err)
			}
			slotV3, err := a.trialSlotName()
			if err != nil || !isImmutableSlot(slotV3) {
				t.Fatalf("TrialSlot v3=%q err=%v", slotV3, err)
			}
			for _, scratch := range []string{"stage-cut-1", "trash-half-deleted"} {
				if _, err := os.Stat(filepath.Join(dir, scratch)); !os.IsNotExist(err) {
					t.Fatalf("leftover scratch %s was not cleaned: %v", scratch, err)
				}
			}

			// 3. Interrupted AcceptBootSet before atomic selector flip (read-only dir):
			// active slotV2 AND staged slotV3 stay complete; restart succeeds.
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			if err := a.AcceptBootSet(ctx); err == nil {
				t.Fatal("expected read-only AcceptBootSet to fail")
			}
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			assertBootable("after failed AcceptBootSet", slotV2, "kernel-v2")
			if err := newAdapter().AcceptBootSet(ctx); err != nil {
				t.Fatalf("restart AcceptBootSet after fault cleared: %v", err)
			}
			assertBootable("after restarted AcceptBootSet", slotV3, "kernel-v3")
			if got, err := os.ReadFile(filepath.Join(dir, slotV2, "Image")); err != nil || string(got) != "kernel-v2" {
				t.Fatalf("AcceptBootSet failed to preserve prior %s: got=%q err=%v", slotV2, string(got), err)
			}

			// 4. Interrupted RollbackBootSet after clearing trial selector and before
			// retiring failed slotV4: active slotV3 stays bootable, trial selector is
			// gone, and next StageBootSet + RollbackBootSet cleanly succeeds.
			if staged, err := StageBootSetIfChangedForRoot(ctx, v3, v4, "root-v4", a); err != nil || !staged {
				t.Fatalf("stage v4 for rollback test: staged=%v err=%v", staged, err)
			}
			slotV4, err := a.trialSlotName()
			if err != nil {
				t.Fatal(err)
			}
			if err := a.clearTrialSelector(ctx); err != nil {
				t.Fatalf("simulate partial rollback (selector cleared): %v", err)
			}
			assertBootable("after partial rollback", slotV3, "kernel-v3")
			if staged, err := StageBootSetIfChangedForRoot(ctx, v3, v4, "root-v4", a); err != nil || !staged {
				t.Fatalf("re-stage v4 (reuses intact immutable slot): staged=%v err=%v", staged, err)
			}
			if err := a.RollbackBootSet(ctx); err != nil {
				t.Fatalf("complete rollback: %v", err)
			}
			assertBootable("after complete rollback", slotV3, "kernel-v3")
			if _, err := os.Stat(filepath.Join(dir, slotV4)); !os.IsNotExist(err) {
				t.Fatalf("rollback left failed slot %s: %v", slotV4, err)
			}

			// 5. Malformed trial selector returns ErrBootSetAmbiguous and deletes nothing.
			if layout == "pi4" {
				if err := os.WriteFile(filepath.Join(dir, pi4TrybootFile), []byte("os_prefix=../escape/\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(dir, bootSetTrialSelectorFile), []byte("../escape\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.RollbackBootSet(ctx); !errors.Is(err, ErrBootSetAmbiguous) {
				t.Fatalf("expected ErrBootSetAmbiguous on malformed trial selector, got %v", err)
			}
			if _, err := StageBootSetIfChangedForRoot(ctx, v3, v4, "root-v4", a); !errors.Is(err, ErrBootSetAmbiguous) {
				t.Fatalf("expected StageBootSet to refuse malformed trial selector, got %v", err)
			}
			assertBootable("after malformed trial selector", slotV3, "kernel-v3")
		})
	}
}

// TestReadRunningBootSlotEvidenceAndVerify checks F3: reliable running-slot
// evidence reading from Pi 4 /proc/device-tree/chosen and /proc/cmdline, plus
// fail-closed VerifyTrialBootSlot rejection when evidence is unavailable,
// mismatched, conflicting, or missing Pi 4 tryboot confirmation.
func TestReadRunningBootSlotEvidenceAndVerify(t *testing.T) {
	const slotA = "bs-0000000000000001"
	const slotB = "bs-0000000000000002"

	// 1. Unavailable /proc fails closed.
	emptyProc := t.TempDir()
	ev := ReadRunningBootSlotEvidence(emptyProc)
	if ev.Available {
		t.Fatalf("expected unavailable evidence for empty proc, got %+v", ev)
	}
	dirBoot := t.TempDir()
	if err := VerifyTrialBootSlot(dirBoot, slotA, slotB, ev); !errors.Is(err, ErrUntriedBootSet) {
		t.Fatalf("expected ErrUntriedBootSet when unavailable, got %v", err)
	}

	// 2. Pi 4 Device Tree with os_prefix=slotB and bootloader/tryboot=1 passes;
	// tryboot=0 (cold boot) or missing tryboot or wrong slot fails closed.
	pi4Boot := t.TempDir()
	if err := os.WriteFile(filepath.Join(pi4Boot, pi4ConfigFile), []byte("os_prefix="+slotA+"/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pi4Proc := t.TempDir()
	chosenDir := filepath.Join(pi4Proc, "device-tree", "chosen")
	if err := os.MkdirAll(filepath.Join(chosenDir, "bootloader"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chosenDir, "os_prefix"), []byte(slotB+"/\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chosenDir, "bootloader", "tryboot"), []byte{0, 0, 0, 1}, 0o644); err != nil {
		t.Fatal(err)
	}
	evPi4 := ReadRunningBootSlotEvidence(pi4Proc)
	if !evPi4.Available || evPi4.Slot != slotB || !evPi4.TrybootVerified || !evPi4.RequiresTryboot {
		t.Fatalf("unexpected Pi 4 DT evidence: %+v", evPi4)
	}
	if err := VerifyTrialBootSlot(pi4Boot, slotA, slotB, evPi4); err != nil {
		t.Fatalf("expected verified Pi 4 tryboot evidence to pass, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(chosenDir, "bootloader", "tryboot"), []byte{0, 0, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	evPi4NoTry := ReadRunningBootSlotEvidence(pi4Proc)
	if err := VerifyTrialBootSlot(pi4Boot, slotA, slotB, evPi4NoTry); !errors.Is(err, ErrUntriedBootSet) {
		t.Fatalf("expected Pi 4 tryboot=0 to fail closed with ErrUntriedBootSet, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(chosenDir, "os_prefix"), []byte(slotA+"/\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chosenDir, "bootloader", "tryboot"), []byte{0, 0, 0, 1}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTrialBootSlot(pi4Boot, slotA, slotB, ReadRunningBootSlotEvidence(pi4Proc)); !errors.Is(err, ErrUntriedBootSet) {
		t.Fatalf("expected mismatched Pi 4 os_prefix to fail closed, got %v", err)
	}

	// 3. /proc/cmdline spacewave.boot_slot=<slotB> passes; conflicts fail closed.
	cmdProc := t.TempDir()
	if err := os.WriteFile(filepath.Join(cmdProc, "cmdline"), []byte("console=ttyS0 spacewave.boot_slot="+slotB+" quiet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	evCmd := ReadRunningBootSlotEvidence(cmdProc)
	if !evCmd.Available || evCmd.Slot != slotB {
		t.Fatalf("unexpected cmdline evidence: %+v", evCmd)
	}
	if err := VerifyTrialBootSlot(dirBoot, slotA, slotB, evCmd); err != nil {
		t.Fatalf("expected matching cmdline evidence to pass, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(cmdProc, "cmdline"), []byte("spacewave.boot_slot="+slotA+" spacewave.boot_slot="+slotB+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if evConflict := ReadRunningBootSlotEvidence(cmdProc); evConflict.Available {
		t.Fatalf("expected conflicting cmdline boot_slot to fail closed, got %+v", evConflict)
	}
}

// TestBootSetSelectorSwitchDefaultOffAndOptIn verifies that firmware selector
// updates are OFF by default, that only SPACEWAVE_OS_BOOT_SET_SELECTOR=1 opts
// in, and that default-off leaves FAT boot-set directories untouched.
func TestBootSetSelectorSwitchDefaultOffAndOptIn(t *testing.T) {
	// Verify default-off for unset and non-"1" values, and opt-in for "1".
	for _, val := range []string{"", "0", "false", "true", "yes", "on"} {
		t.Setenv(BootSetSelectorEnv, val)
		if BootSetSelectorEnabled() {
			t.Fatalf("expected BootSetSelectorEnabled=false for %q", val)
		}
		if got := BootSetMountDir(); got != "" {
			t.Fatalf("expected BootSetMountDir=\"\" for %q, got %q", val, got)
		}
	}

	// Build a Pi 4 FAT directory with tryboot.txt and scratch dirs, and verify
	// default-off refuses tryboot, reconciliation, preparation, and staging
	// without modifying or deleting a single file.
	t.Setenv(BootSetSelectorEnv, "")
	pi4Dir := t.TempDir()
	cfgOrig := "arm_64bit=1\nos_prefix=active/\n"
	tryOrig := "arm_64bit=1\nos_prefix=bs-0000000000000001/\n"
	if err := os.WriteFile(filepath.Join(pi4Dir, pi4ConfigFile), []byte(cfgOrig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pi4Dir, pi4TrybootFile), []byte(tryOrig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pi4Dir, "stage-keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pi4Dir, "trash-keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ShouldTrybootRebootDir(pi4Dir) {
		t.Fatal("expected ShouldTrybootRebootDir=false when selector switch is off")
	}
	if _, err := reconcileAcceptedBootSet(context.Background(), nil, "", pi4Dir, nil); !errors.Is(err, ErrBootSetSelectorDisabled) {
		t.Fatalf("expected ErrBootSetSelectorDisabled from reconcileAcceptedBootSet, got %v", err)
	}
	if err := prepareAcceptedBootSet(context.Background(), nil, "", pi4Dir, nil, true, BootSlotEvidence{}); !errors.Is(err, ErrBootSetSelectorDisabled) {
		t.Fatalf("expected ErrBootSetSelectorDisabled from prepareAcceptedBootSet, got %v", err)
	}
	if _, err := stageBootSetFromStore(context.Background(), nil, "", pi4Dir, nil, nil); !errors.Is(err, ErrBootSetSelectorDisabled) {
		t.Fatalf("expected ErrBootSetSelectorDisabled from stageBootSetFromStore, got %v", err)
	}
	for _, keep := range []string{"stage-keep", "trash-keep"} {
		if _, err := os.Stat(filepath.Join(pi4Dir, keep)); err != nil {
			t.Fatalf("default-off modified %s: %v", keep, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(pi4Dir, pi4ConfigFile)); err != nil || string(got) != cfgOrig {
		t.Fatalf("default-off modified config.txt: got=%q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(pi4Dir, pi4TrybootFile)); err != nil || string(got) != tryOrig {
		t.Fatalf("default-off modified tryboot.txt: got=%q err=%v", string(got), err)
	}

	// Explicit opt-in enables the switch and tryboot detection.
	t.Setenv(BootSetSelectorEnv, "1")
	if !BootSetSelectorEnabled() {
		t.Fatal("expected BootSetSelectorEnabled=true for \"1\"")
	}
	if !ShouldTrybootRebootDir(pi4Dir) {
		t.Fatal("expected ShouldTrybootRebootDir=true when SPACEWAVE_OS_BOOT_SET_SELECTOR=1")
	}
}
