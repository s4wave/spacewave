//go:build !windows

package sandbox_kvmqemu_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
)

// mockSpec returns a spec that boots the mock QEMU at qemuPath.
func mockSpec(qemuPath string) *forge_sandbox.SandboxSpec {
	return &forge_sandbox.SandboxSpec{
		IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
		NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:         []string{"/init"},
		MilliCpu:           1000,
		MemoryBytes:        256 << 20,
		StopTimeoutSeconds: 1,
		Backend: &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{QemuPath: qemuPath},
		},
	}
}

// newMockRuntime returns a runtime over baseDir whose host can run the mock QEMU.
func newMockRuntime(baseDir, qemuPath string) *sandbox_kvmqemu.Runtime {
	return sandbox_kvmqemu.NewRuntime(baseDir, nil, func() sandbox_kvmqemu.HostCapabilities {
		return sandbox_kvmqemu.HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: qemuPath}
	})
}

// newShortDir returns a temporary directory whose path fits a Unix socket.
func newShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sw-kvm-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// qemuPIDs returns the live processes started for the VM named id in baseDir.
func qemuPIDs(t *testing.T, baseDir, id string) []int {
	// Match the pidfile argument, which no other process carries.
	t.Helper()
	out, err := exec.Command("ps", "-axww", "-o", "pid=,stat=,command=").Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	var pids []int
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 3 || strings.HasPrefix(fields[1], "Z") {
			continue
		}
		if !strings.Contains(line, " -pidfile "+filepath.Join(baseDir, id, "qemu.pid")+" ") {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// waitNoQEMU fails unless every process of the VM named id exits soon.
func waitNoQEMU(t *testing.T, baseDir, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(qemuPIDs(t, baseDir, id)) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("QEMU of %s still runs as %v", id, qemuPIDs(t, baseDir, id))
}

// startOrphan leaves a mock VM running without a daemon, as a host without a
// parent-death signal does when the daemon dies. It returns the VM's PID.
func startOrphan(t *testing.T, baseDir, qemuPath, id string) int {
	// Find the PID of a process that has exited, to name as the owner.
	t.Helper()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}

	// Start the VM from a shell that exits, so init adopts the VM.
	dir := filepath.Join(baseDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := exec.Command("/bin/sh", "-c", `"$@" >/dev/null 2>&1 &`, "sh", qemuPath,
		"-pidfile", filepath.Join(dir, "qemu.pid"),
		"-qmp", "unix:"+filepath.Join(dir, "qmp.sock")+",server=on",
		"-serial", "file:"+filepath.Join(dir, "serial.log"),
		"-name", id+".owner-"+strconv.Itoa(dead.Process.Pid),
	)
	if err := launcher.Run(); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(dir, "qmp.sock"))
	pids := qemuPIDs(t, baseDir, id)
	if len(pids) != 1 {
		t.Fatalf("orphan %s runs as %v, want one process", id, pids)
	}
	t.Cleanup(func() { _ = syscall.Kill(pids[0], syscall.SIGKILL) })
	return pids[0]
}

// TestHelperDaemon is a daemon process for TestDaemonKilled. It starts one VM and
// waits to be killed.
func TestHelperDaemon(t *testing.T) {
	// Return immediately during normal go test runs.
	baseDir := os.Getenv("SPACEWAVE_TEST_DAEMON_DIR")
	if baseDir == "" {
		return
	}
	rt := newMockRuntime(baseDir, os.Getenv("SPACEWAVE_TEST_DAEMON_QEMU"))
	spec := mockSpec(os.Getenv("SPACEWAVE_TEST_DAEMON_QEMU"))
	if _, err := rt.Start(t.Context(), &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: spec}); err != nil {
		t.Fatal(err)
	}

	// Retire idle threads, so a VM tied to the wrong thread dies early.
	for range 50 {
		done := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			close(done)
		}()
		<-done
	}
	time.Sleep(time.Minute)
}

// TestDaemonKilled kills a daemon with SIGKILL while its VM runs, and checks that
// no VM survives the next daemon's start.
func TestDaemonKilled(t *testing.T) {
	// Run a separate daemon process until its VM is up.
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	daemon := exec.Command(exe, "-test.run=^TestHelperDaemon$")
	daemon.Env = append(os.Environ(), "SPACEWAVE_TEST_DAEMON_DIR="+baseDir, "SPACEWAVE_TEST_DAEMON_QEMU="+qemuPath)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(baseDir, "vm", "qmp.sock"))

	// The VM outlives the threads the daemon retires, and a second daemon's sweep
	// leaves it alone while its own daemon lives.
	time.Sleep(200 * time.Millisecond)
	next := newMockRuntime(baseDir, qemuPath)
	if reaped, err := next.ReapOrphans(t.Context()); err != nil || len(reaped) != 0 {
		t.Fatalf("ReapOrphans beside a live daemon = %v, %v, want none", reaped, err)
	}
	if pids := qemuPIDs(t, baseDir, "vm"); len(pids) != 1 {
		t.Fatalf("VM of a live daemon runs as %v, want one process", pids)
	}

	// Kill the daemon as a crash would. Linux kills the VM with it.
	if err := daemon.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = daemon.Wait()
	if runtime.GOOS == "linux" {
		waitNoQEMU(t, baseDir, "vm")
	}

	// The next daemon's sweep leaves none anywhere, and its ledger can confirm the
	// stop of the VM it never started.
	if _, err := next.ReapOrphans(t.Context()); err != nil {
		t.Fatalf("ReapOrphans: %v", err)
	}
	waitNoQEMU(t, baseDir, "vm")
	receipt, err := next.Stop(t.Context(), "vm")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop after crash = %+v, %v, want stopped", receipt, err)
	}
}

// TestReapOrphans checks that the sweep stops every orphan and no VM of a live
// daemon.
func TestReapOrphans(t *testing.T) {
	// Run two orphans beside a VM this process owns.
	ctx := t.Context()
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	startOrphan(t, baseDir, qemuPath, "orphan-1")
	startOrphan(t, baseDir, qemuPath, "orphan-2")
	owner := newMockRuntime(baseDir, qemuPath)
	if _, err := owner.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "live", Spec: mockSpec(qemuPath)}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.StopAll(context.WithoutCancel(ctx)) }()

	// Sweep with another runtime, as a second Worker on the host would.
	reaped, err := newMockRuntime(baseDir, qemuPath).ReapOrphans(ctx)
	if err != nil || !slices.Equal(reaped, []string{"orphan-1", "orphan-2"}) {
		t.Fatalf("ReapOrphans = %v, %v, want both orphans", reaped, err)
	}
	waitNoQEMU(t, baseDir, "orphan-1")
	waitNoQEMU(t, baseDir, "orphan-2")
	if pids := qemuPIDs(t, baseDir, "live"); len(pids) != 1 {
		t.Fatalf("live VM runs as %v after the sweep, want one process", pids)
	}
}

// TestStartOverOrphan checks that a new VM replaces an orphan in its own runtime
// directory and refuses to replace a live one.
func TestStartOverOrphan(t *testing.T) {
	// Start over the orphan.
	ctx := t.Context()
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	orphan := startOrphan(t, baseDir, qemuPath, "vm")
	rt := newMockRuntime(baseDir, qemuPath)
	req := &forge_sandbox.StartRequest{RuntimeID: "vm", Spec: mockSpec(qemuPath)}
	if _, err := rt.Start(ctx, req); err != nil {
		t.Fatalf("Start over an orphan: %v", err)
	}
	defer func() { _ = rt.StopAll(context.WithoutCancel(ctx)) }()
	if pids := qemuPIDs(t, baseDir, "vm"); len(pids) != 1 || pids[0] == orphan {
		t.Fatalf("VM runs as %v, want one process other than orphan %d", pids, orphan)
	}

	// Refuse the same directory from this runtime and from another one.
	if _, err := rt.Start(ctx, req); err == nil {
		t.Fatal("Start accepted a runtime ID that is running")
	}
	if _, err := newMockRuntime(baseDir, qemuPath).Start(ctx, req); err == nil {
		t.Fatal("Start accepted a directory another runtime uses")
	}
	if pids := qemuPIDs(t, baseDir, "vm"); len(pids) != 1 {
		t.Fatalf("VM runs as %v after refused starts, want one process", pids)
	}
}

// TestStopIgnoresReusedPID checks that a stale pidfile naming an unrelated process
// neither gets that process killed nor keeps the capacity.
func TestStopIgnoresReusedPID(t *testing.T) {
	// Leave a pidfile whose PID now belongs to another program.
	baseDir := newShortDir(t)
	bystander := exec.Command("sleep", "30")
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = bystander.Process.Kill()
		_ = bystander.Wait()
	}()
	dir := filepath.Join(baseDir, "vm")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte(strconv.Itoa(bystander.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}

	// Stop reports the VM gone and leaves the bystander alone.
	receipt, err := newMockRuntime(baseDir, "unused").Stop(t.Context(), "vm")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop = %+v, %v, want stopped", receipt, err)
	}
	if err := bystander.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("Stop killed an unrelated process: %v", err)
	}
}

// TestStopFindsVMWithoutFiles checks that Stop finds a VM whose pidfile and socket
// are gone, rather than reporting it stopped.
func TestStopFindsVMWithoutFiles(t *testing.T) {
	// Remove everything the orphan wrote.
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	startOrphan(t, baseDir, qemuPath, "vm")
	if err := os.RemoveAll(filepath.Join(baseDir, "vm")); err != nil {
		t.Fatal(err)
	}

	// Stop still confirms the exit of the process itself.
	receipt, err := newMockRuntime(baseDir, qemuPath).Stop(t.Context(), "vm")
	if err != nil || !receipt.GetRuntimeStopped() {
		t.Fatalf("Stop = %+v, %v, want stopped", receipt, err)
	}
	if pids := qemuPIDs(t, baseDir, "vm"); len(pids) != 0 {
		t.Fatalf("Stop reported stopped while QEMU runs as %v", pids)
	}
}

// TestStopAfterCancel cancels the walk that started VMs which ignore every polite
// request, and checks that each stop under the canceled context still kills its VM
// before it reports it stopped. A stop that sometimes gave up at the canceled
// context would fail for one of the VMs.
func TestStopAfterCancel(t *testing.T) {
	// Start VMs that ignore QMP and SIGTERM.
	t.Setenv("SPACEWAVE_MOCK_QEMU_STUBBORN", "1")
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	rt := newMockRuntime(baseDir, qemuPath)
	defer func() { _ = rt.StopAll(context.Background()) }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := make(map[string]*forge_sandbox.StartResult)
	for i := range 8 {
		id := "vm-" + strconv.Itoa(i)
		res, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: id, Generation: 3, Spec: mockSpec(qemuPath)})
		if err != nil {
			t.Fatal(err)
		}
		waitForFile(t, filepath.Join(baseDir, id, "qmp.sock"))
		results[id] = res
	}

	// Canceling the start's context alone leaves each VM to its owner.
	cancel()
	for id, res := range results {
		if _, _, err := res.Wait(ctx); err == nil {
			t.Fatalf("%s: Wait returned no error after cancellation", id)
		}
		if pids := qemuPIDs(t, baseDir, id); len(pids) != 1 {
			t.Fatalf("%s runs as %v after cancellation, want one process", id, pids)
		}

		// The owner's stop kills it, although the context has ended.
		receipt, err := rt.Stop(ctx, id)
		if err != nil || !receipt.GetRuntimeStopped() || receipt.GetGeneration() != 3 {
			t.Fatalf("Stop(%s) = %+v, %v, want generation 3 stopped", id, receipt, err)
		}
		if pids := qemuPIDs(t, baseDir, id); len(pids) != 0 {
			t.Fatalf("Stop reported %s stopped while QEMU runs as %v", id, pids)
		}
	}
}

// TestStopAll checks that a Worker's exit stops every VM, including when its
// owners race it.
func TestStopAll(t *testing.T) {
	// Start three VMs together.
	ctx := t.Context()
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	rt := newMockRuntime(baseDir, qemuPath)
	ids := []string{"vm-1", "vm-2", "vm-3"}
	for _, id := range ids {
		if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: id, Spec: mockSpec(qemuPath)}); err != nil {
			t.Fatal(err)
		}
	}

	// Stop one through its owner while the Worker stops all of them.
	ownerDone := make(chan error, 1)
	go func() {
		_, err := rt.Stop(ctx, "vm-2")
		ownerDone <- err
	}()
	if err := rt.StopAll(ctx); err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if err := <-ownerDone; err != nil {
		t.Fatalf("Stop beside StopAll: %v", err)
	}
	for _, id := range ids {
		if pids := qemuPIDs(t, baseDir, id); len(pids) != 0 {
			t.Fatalf("%s still runs as %v", id, pids)
		}
	}
}
