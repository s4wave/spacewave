package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// procHelperVar makes the test binary act as the first process of a sandbox.
const procHelperVar = "SPACEWAVE_TEST_PROC_HELPER"

// TestMain runs the helper in the sandbox that TestMountProc starts.
func TestMain(m *testing.M) {
	if os.Getenv(procHelperVar) == "" {
		os.Exit(m.Run())
	}
	if err := errors.Join(mountProc(), checkProc()); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

// checkProc tries to reach the host through /proc.
func checkProc() error {
	// See only this process.
	if pid, err := os.Readlink("/proc/self"); err != nil || pid != "1" {
		return errors.New("/proc/self is " + pid)
	}

	// Fail to change what programs the host's kernel runs.
	for _, name := range []string{"/proc/sys/kernel/core_pattern", "/proc/sysrq-trigger"} {
		file, err := os.OpenFile(name, os.O_WRONLY, 0)
		if err == nil {
			_ = file.Close()
			return errors.New("opened " + name + " for writing")
		}
	}
	if err := unix.Mount("", "/proc/sys", "", unix.MS_BIND|unix.MS_REMOUNT, ""); !errors.Is(err, unix.EPERM) {
		return errors.New("a remount of /proc/sys was not refused")
	}
	if err := unix.Unmount("/proc/sys", 0); !errors.Is(err, unix.EPERM) {
		return errors.New("an unmount of /proc/sys was not refused")
	}

	// Read nothing of the host's memory.
	core, err := os.Open("/proc/kcore")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer core.Close()
	if n, err := core.Read(make([]byte, 16)); n != 0 || !errors.Is(err, io.EOF) {
		return errors.New("/proc/kcore has contents")
	}
	return nil
}

// TestMountProc runs mountProc as the first process of a PID namespace, whose
// root user is the host's, and tries to reach the host from there. It needs root
// and a test binary without shared libraries.
func TestMountProc(t *testing.T) {
	// Build a root file system with this binary and /dev/null.
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	root := t.TempDir()

	// A mount for temporary files may refuse device nodes, so use one of our own.
	if err := unix.Mount("tmpfs", root, "tmpfs", 0, ""); err != nil {
		t.Skipf("mount a root that can hold devices: %v", err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(root, 0); err != nil {
			t.Error(err)
		}
	})

	// Copy the binary and make the device.
	binary, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "init"), binary, 0o755); err != nil { //nolint:gosec // the test runs it
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dev"), 0o755); err != nil { //nolint:gosec // as in a sandbox
		t.Fatal(err)
	}
	if err := unix.Mknod(filepath.Join(root, "dev/null"), unix.S_IFCHR|0o666, int(unix.Mkdev(1, 3))); err != nil {
		t.Skipf("make /dev/null: %v", err)
	}

	// Run it in namespaces of its own.
	cmd := exec.CommandContext(t.Context(), "/init")
	cmd.Dir = "/"
	cmd.Env = []string{procHelperVar + "=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: root, Cloneflags: unix.CLONE_NEWPID, Unshareflags: unix.CLONE_NEWNS}
	out, err := cmd.CombinedOutput()
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		t.Skipf("start the helper: %v", err)
	}
	if err != nil {
		t.Fatalf("%v: %s", err, strings.TrimSpace(string(out)))
	}
}
