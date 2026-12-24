package os_qemu_test

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	os_qemu "github.com/s4wave/spacewave/os/qemu"
)

// fakeQemuEnv makes the test binary act as QEMU when set, to one of the modes
// below.
const fakeQemuEnv = "SPACEWAVE_TEST_FAKE_QEMU"

const (
	// fakeQemuSlow writes the pidfile and opens the sockets after a delay.
	fakeQemuSlow = "slow"
	// fakeQemuExit exits before it writes the pidfile.
	fakeQemuExit = "exit"
)

// TestMain runs the fake QEMU when StartSession launched this binary as one.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeQemuEnv); mode != "" {
		runFakeQemu(mode)
		return
	}
	os.Exit(m.Run())
}

// runFakeQemu starts as slowly as a loaded host's QEMU does, publishes the
// session files its arguments name, and runs until it is killed.
func runFakeQemu(mode string) {
	time.Sleep(200 * time.Millisecond)
	if mode == fakeQemuExit {
		os.Exit(3)
	}
	for i, arg := range os.Args {
		switch arg {
		case "-pidfile":
			if err := os.WriteFile(os.Args[i+1], []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
				panic(err)
			}
		case "-qmp", "-chardev":
			path, _, _ := strings.Cut(os.Args[i+1], ",server")
			path = path[strings.Index(path, "/"):]
			lis, err := net.Listen("unix", path)
			if err != nil {
				panic(err)
			}
			defer lis.Close()
		}
	}
	time.Sleep(time.Minute)
}

// fakeSessionConfig returns a config that launches the fake QEMU in mode, with
// a stale pidfile naming this live test process in its runtime directory.
func fakeSessionConfig(t *testing.T, mode string) *os_qemu.SessionConfig {
	t.Helper()
	t.Setenv(fakeQemuEnv, mode)

	// Keep the path short enough for a Unix socket address.
	dir, err := os.MkdirTemp("", "osq")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	return &os_qemu.SessionConfig{
		QemuPath:   os.Args[0],
		RuntimeDir: dir,
		KernelPath: "/kernel",
		Accel:      "tcg",
		Stderr:     io.Discard,
	}
}

// TestRunConsoleAllowsOperatorPaths verifies that the console boots the QEMU and
// images its operator names, by relative path too, and creates the directory of
// the GuestBridge socket.
func TestRunConsoleAllowsOperatorPaths(t *testing.T) {
	// Name the images relative to a directory short enough for a Unix socket.
	t.Setenv(fakeQemuEnv, fakeQemuExit)
	t.Setenv("SPACEWAVE_DESKTOP_HOST_LOCK", "")
	dir, err := os.MkdirTemp("", "osq")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Chdir(dir)
	for _, name := range []string{"kernel", "disk"} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Run the fake QEMU, which exits with its own code.
	opts := &os_qemu.ConsoleOptions{
		QemuPath:          os.Args[0],
		KernelPath:        "kernel",
		DiskPath:          "disk",
		GuestBridgeSocket: filepath.Join("bridge", "gb.sock"),
		Accel:             "tcg",
		BaseDir:           filepath.Join(dir, "vms"),
		Stdout:            io.Discard,
		Stderr:            io.Discard,
	}
	if code, err := os_qemu.RunConsole(t.Context(), opts); err != nil || code != 3 {
		t.Fatalf("RunConsole = %d, %v, want the fake QEMU's exit code 3", code, err)
	}
}

// TestStartSessionReportsRunningAtOnce verifies that a session whose QEMU is
// slow to start is inspectable and attachable once StartSession returns.
func TestStartSessionReportsRunningAtOnce(t *testing.T) {
	cfg := fakeSessionConfig(t, fakeQemuSlow)
	sess, err := os_qemu.StartSession(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os_qemu.InspectSessionDir(cfg.RuntimeDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Running || info.PID != sess.Info().PID {
		t.Fatalf("status after start = running %v, pid %d, want pid %d", info.Running, info.PID, sess.Info().PID)
	}
	conn, err := net.Dial("unix", info.ConsoleSocket)
	if err != nil {
		t.Fatalf("dial console after start: %v", err)
	}
	_ = conn.Close()
}

// TestStartSessionReportsEarlyExit verifies that a QEMU that exits during
// startup is an error and not a started session.
func TestStartSessionReportsEarlyExit(t *testing.T) {
	cfg := fakeSessionConfig(t, fakeQemuExit)
	if _, err := os_qemu.StartSession(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "exited during startup") {
		t.Fatalf("StartSession error = %v, want an early exit", err)
	}
}
