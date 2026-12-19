package os_build_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	os_build "github.com/s4wave/spacewave/os/build"
)

// TestBoardQEMUVerifySuccessAndFailClosed exercises VerifyQEMUBoot against a
// deterministic fake serial-console emulator script without requiring KVM or
// host device access.
func TestBoardQEMUVerifySuccessAndFailClosed(t *testing.T) {
	// Stage dummy kernel and initrd files plus a fake QEMU serial console script.
	dir := t.TempDir()
	kernel := filepath.Join(dir, "bzImage")
	initrd := filepath.Join(dir, "rootfs.cpio")
	writeTestFile(t, kernel, "fake-kernel-bytes")
	writeTestFile(t, initrd, "fake-initrd-bytes")

	fakeQEMU := filepath.Join(dir, "fake-qemu.sh")
	argsFile := filepath.Join(dir, "qemu-args.txt")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$@" > "` + argsFile + `"
printf '[    0.000000] Linux version 7.3.9 (spacewave@forge) #1 SMP PREEMPT_DYNAMIC\n'
printf 'Welcome to SkiffOS 2026.08-78-g88fedcca!\n'
printf '[  OK  ] Finished SkiffOS early-init.\n'
printf 'skiffos-88fedcca login: '
IFS= read -r user || exit 1
if [ "$user" != "root" ]; then
  printf 'Login incorrect\n'
  exit 1
fi
printf '# '
IFS= read -r cmd || exit 1
printf 'Linux skiffos-88fedcca 7.3.9 #1 SMP x86_64 GNU/Linux\n'
printf 'NAME=SkiffOS\n'
printf 'SPACEWAVE_BOARD_QEMU_USERSPACE_OK\n'
exit 0
`
	if err := os.WriteFile(fakeQEMU, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Verify successful interactive serial login, userspace probe, boot-clean.sh flags, and saved log.
	logPath := filepath.Join(dir, "logs", "qemu.log")
	res, err := os_build.VerifyQEMUBoot(t.Context(), &os_build.QEMUBootSpec{
		QEMUBinary:               fakeQEMU,
		KernelPath:               kernel,
		InitrdPath:               initrd,
		Timeout:                  10 * time.Second,
		ExpectedKernelSubstring:  "Linux version 7.3.9",
		ExpectedUserspaceMarkers: []string{"Finished SkiffOS early-init.", "NAME=SkiffOS", "SPACEWAVE_BOARD_QEMU_USERSPACE_OK"},
		ConsoleLogPath:           logPath,
	})
	if err != nil {
		t.Fatalf("VerifyQEMUBoot failed: %v (log=%q)", err, res.ConsoleLog)
	}
	if !res.SawLoginPrompt || !res.ExitedCleanly {
		t.Fatalf("SawLoginPrompt=%v ExitedCleanly=%v, want true/true", res.SawLoginPrompt, res.ExitedCleanly)
	}
	if !strings.Contains(res.KernelBanner, "Linux version 7.3.9") {
		t.Fatalf("unexpected KernelBanner %q", res.KernelBanner)
	}
	if len(res.MatchedMarkers) != 3 {
		t.Fatalf("MatchedMarkers=%v, want 3 markers", res.MatchedMarkers)
	}
	argsRaw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read captured qemu args: %v", err)
	}
	argsText := string(argsRaw)
	for _, want := range []string{"q35", "max", "virtio-rng-pci", "snapshot=on", "-nic", "none"} {
		if !strings.Contains(argsText, want) {
			t.Fatalf("qemu args missing %q:\n%s", want, argsText)
		}
	}
	if strings.Contains(argsText, "kvm") {
		t.Fatalf("qemu args must never enable kvm: %s", argsText)
	}
	savedLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read saved console log: %v", err)
	}
	if !strings.Contains(string(savedLog), "SPACEWAVE_BOARD_QEMU_USERSPACE_OK") {
		t.Fatalf("saved console log missing marker: %s", string(savedLog))
	}

	// Verify fail-closed when expected kernel version does not match.
	if _, err := os_build.VerifyQEMUBoot(t.Context(), &os_build.QEMUBootSpec{
		QEMUBinary:              fakeQEMU,
		KernelPath:              kernel,
		InitrdPath:              initrd,
		Timeout:                 10 * time.Second,
		ExpectedKernelSubstring: "Linux version 6.99.0",
	}); !errors.Is(err, os_build.ErrInvalidArtifact) {
		t.Fatalf("wrong kernel version err=%v, want ErrInvalidArtifact", err)
	}

	// Verify fail-closed when required userspace marker is absent.
	if _, err := os_build.VerifyQEMUBoot(t.Context(), &os_build.QEMUBootSpec{
		QEMUBinary:               fakeQEMU,
		KernelPath:               kernel,
		InitrdPath:               initrd,
		Timeout:                  10 * time.Second,
		ExpectedKernelSubstring:  "Linux version 7.3.9",
		ExpectedUserspaceMarkers: []string{"NEVER_PRINTED_MARKER"},
	}); !errors.Is(err, os_build.ErrInvalidArtifact) {
		t.Fatalf("missing userspace marker err=%v, want ErrInvalidArtifact", err)
	}

	// Verify spec validation rejects missing kernel/initrd files.
	if _, err := os_build.VerifyQEMUBoot(t.Context(), &os_build.QEMUBootSpec{
		QEMUBinary: fakeQEMU,
		KernelPath: filepath.Join(dir, "missing-bzImage"),
		InitrdPath: initrd,
	}); !errors.Is(err, os_build.ErrInvalidSpec) {
		t.Fatalf("missing kernel err=%v, want ErrInvalidSpec", err)
	}
}
