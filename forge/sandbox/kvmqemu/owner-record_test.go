//go:build linux || darwin

package sandbox_kvmqemu_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// TestOwnerRecordPersistedAndReapedOnCrash verifies that Start writes a
// verified qemu.owner.json record, graceful StopAll removes it, and a restarted
// runtime's ReapOrphans sweeps an orphaned QEMU process verified by boot ID,
// start time, process group, and command line.
func TestOwnerRecordPersistedAndReapedOnCrash(t *testing.T) {
	// Start one VM and verify qemu.owner.json records its live identity.
	ctx := t.Context()
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	rt := newMockRuntime(baseDir, qemuPath)
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "live-vm", Spec: mockSpec(qemuPath)}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(baseDir, "live-vm", "qmp.sock"))

	// Check that qemu.owner.json matches the live QEMU PID and this daemon.
	ownerPath := filepath.Join(baseDir, "live-vm", "qemu.owner.json")
	data, err := os.ReadFile(ownerPath)
	if err != nil {
		t.Fatalf("ReadFile(qemu.owner.json): %v", err)
	}
	rec, err := device_reclaim.UnmarshalProcessRecord(data)
	if err != nil {
		t.Fatalf("UnmarshalProcessRecord: %v", err)
	}
	pids := qemuPIDs(t, baseDir, "live-vm")
	if len(pids) != 1 || rec.PID != pids[0] || rec.PGID != pids[0] || rec.DaemonPID != os.Getpid() {
		t.Fatalf("owner record = %+v, live pids = %v, daemon = %d", rec, pids, os.Getpid())
	}

	// Verify graceful StopAll stops QEMU and removes qemu.owner.json.
	if err := rt.StopAll(ctx); err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	waitNoQEMU(t, baseDir, "live-vm")
	if _, err := os.Stat(ownerPath); !os.IsNotExist(err) {
		t.Fatalf("qemu.owner.json still exists after StopAll: %v", err)
	}

	// Simulate an orphan QEMU left after a daemon crash with a persisted owner record.
	orphanPID := startOrphan(t, baseDir, qemuPath, "crashed-vm")
	bootID, err := device_reclaim.CurrentBootID()
	if err != nil {
		t.Fatalf("CurrentBootID: %v", err)
	}
	orphanStart, err := device_reclaim.ProcessStartTime(orphanPID)
	if err != nil {
		t.Fatalf("ProcessStartTime(orphan): %v", err)
	}
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	crashedRec := device_reclaim.ProcessRecord{
		PID:                  orphanPID,
		PGID:                 orphanPID,
		StartTimeTicks:       orphanStart,
		BootID:               bootID,
		DaemonPID:            dead.Process.Pid,
		DaemonStartTimeTicks: max(orphanStart-1, 1),
		JobKey:               "crashed-vm",
		Owner:                "kvm-qemu",
		RecordedAt:           time.Now().UTC().Format(time.RFC3339Nano),
	}
	encoded, err := crashedRec.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	crashedOwnerPath := filepath.Join(baseDir, "crashed-vm", "qemu.owner.json")
	if err := os.WriteFile(crashedOwnerPath, encoded, 0o600); err != nil {
		t.Fatalf("WriteFile(crashed qemu.owner.json): %v", err)
	}

	// Verify a fresh restarted Runtime reaps the verified orphan and clears its record.
	reaped, err := newMockRuntime(baseDir, qemuPath).ReapOrphans(ctx)
	if err != nil || !slices.Equal(reaped, []string{"crashed-vm"}) {
		t.Fatalf("ReapOrphans = %v, %v, want [crashed-vm]", reaped, err)
	}
	waitNoQEMU(t, baseDir, "crashed-vm")
	if _, err := os.Stat(crashedOwnerPath); !os.IsNotExist(err) {
		t.Fatalf("crashed qemu.owner.json still exists after ReapOrphans: %v", err)
	}
}

// TestOwnerRecordRefusesMismatchedOrUnrelatedPID verifies that ReapOrphans
// never signals a live unrelated process when qemu.owner.json carries a
// mismatched start time, a mismatched boot ID, or a non-QEMU command line.
func TestOwnerRecordRefusesMismatchedOrUnrelatedPID(t *testing.T) {
	// Launch one live unrelated bystander process in its own process group.
	ctx := t.Context()
	baseDir := newShortDir(t)
	bystander := exec.Command("sleep", "60")
	bystander.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := bystander.Start(); err != nil {
		t.Fatalf("start bystander: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-bystander.Process.Pid, syscall.SIGKILL)
		_ = bystander.Wait()
	})

	// Capture the bystander's real kernel identity and a dead daemon PID.
	bootID, err := device_reclaim.CurrentBootID()
	if err != nil {
		t.Fatalf("CurrentBootID: %v", err)
	}
	realStart, err := device_reclaim.ProcessStartTime(bystander.Process.Pid)
	if err != nil {
		t.Fatalf("ProcessStartTime(bystander): %v", err)
	}
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}

	// Write three negative owner records targeting the bystander PID.
	cases := []struct {
		// dir is the runtime directory name.
		dir string
		// rec is the forged or stale owner record.
		rec device_reclaim.ProcessRecord
	}{
		{
			dir: "mismatch-starttime",
			rec: device_reclaim.ProcessRecord{
				PID:                  bystander.Process.Pid,
				PGID:                 bystander.Process.Pid,
				StartTimeTicks:       realStart + 99999,
				BootID:               bootID,
				DaemonPID:            dead.Process.Pid,
				DaemonStartTimeTicks: 1,
				JobKey:               "mismatch-starttime",
				Owner:                "kvm-qemu",
				RecordedAt:           time.Now().UTC().Format(time.RFC3339Nano),
			},
		},
		{
			dir: "mismatch-bootid",
			rec: device_reclaim.ProcessRecord{
				PID:                  bystander.Process.Pid,
				PGID:                 bystander.Process.Pid,
				StartTimeTicks:       realStart,
				BootID:               "00000000-0000-0000-0000-000000000000",
				DaemonPID:            dead.Process.Pid,
				DaemonStartTimeTicks: 1,
				JobKey:               "mismatch-bootid",
				Owner:                "kvm-qemu",
				RecordedAt:           time.Now().UTC().Format(time.RFC3339Nano),
			},
		},
		{
			dir: "mismatch-cmdline",
			rec: device_reclaim.ProcessRecord{
				PID:                  bystander.Process.Pid,
				PGID:                 bystander.Process.Pid,
				StartTimeTicks:       realStart,
				BootID:               bootID,
				DaemonPID:            dead.Process.Pid,
				DaemonStartTimeTicks: 1,
				JobKey:               "mismatch-cmdline",
				Owner:                "kvm-qemu",
				RecordedAt:           time.Now().UTC().Format(time.RFC3339Nano),
			},
		},
	}
	for _, tc := range cases {
		dir := filepath.Join(baseDir, tc.dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		encoded, err := tc.rec.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "qemu.owner.json"), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Run ReapOrphans and verify the bystander survives and stale records are dropped.
	reaped, err := newMockRuntime(baseDir, "unused").ReapOrphans(ctx)
	if err != nil || len(reaped) != 0 {
		t.Fatalf("ReapOrphans = %v, %v, want none", reaped, err)
	}
	if err := bystander.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("ReapOrphans killed unrelated bystander process: %v", err)
	}
	for _, tc := range cases {
		ownerPath := filepath.Join(baseDir, tc.dir, "qemu.owner.json")
		if _, err := os.Stat(ownerPath); !os.IsNotExist(err) {
			t.Fatalf("%s: stale qemu.owner.json not removed: %v", tc.dir, err)
		}
	}
}

// TestAttachRefusesStoppedAndAdoptedInstances verifies that Attach returns
// ErrRuntimeNotFound immediately for a stopped instance or an adopted dead-daemon
// instance rather than dialing a stale vsock CID.
func TestAttachRefusesStoppedAndAdoptedInstances(t *testing.T) {
	// Start and stop one VM, then verify Attach returns ErrRuntimeNotFound.
	ctx := t.Context()
	baseDir, qemuPath := newShortDir(t), writeQMPMockScript(t, t.TempDir())
	rt := newMockRuntime(baseDir, qemuPath)
	t.Cleanup(func() { _ = rt.StopAll(context.WithoutCancel(ctx)) })
	if _, err := rt.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "stopped-vm", Spec: mockSpec(qemuPath)}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForFile(t, filepath.Join(baseDir, "stopped-vm", "qmp.sock"))
	if _, err := rt.Stop(ctx, "stopped-vm"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := rt.Attach(ctx, "stopped-vm", &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		Name: "stopped-vm",
	}); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("Attach(stopped) = %v, want ErrRuntimeNotFound", err)
	}

	// Adopt an orphan VM from a dead daemon and verify Attach refuses it too.
	startOrphan(t, baseDir, qemuPath, "adopted-vm")
	restarted := newMockRuntime(baseDir, qemuPath)
	t.Cleanup(func() { _ = restarted.StopAll(context.WithoutCancel(ctx)) })
	res, err := restarted.Start(ctx, &forge_sandbox.StartRequest{RuntimeID: "probe-id", Spec: mockSpec(qemuPath)})
	if err != nil {
		t.Fatalf("Start(probe-id): %v", err)
	}
	if _, err := restarted.Stop(ctx, "probe-id"); err != nil {
		t.Fatalf("Stop(probe-id): %v", err)
	}
	adoptedIdentity := res.Identity.CloneVT()
	adoptedIdentity.Id = "adopted-vm"
	adoptedIdentity.StopEnv = nil
	recRes, err := restarted.Reconcile(ctx, adoptedIdentity)
	if err != nil || !recRes.Running {
		t.Fatalf("Reconcile(adopted-vm) = %+v, %v, want Running=true", recRes, err)
	}
	if _, err := restarted.Attach(ctx, "adopted-vm", &forge_sandbox.Attachment{
		Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_DISPLAY,
		Name: "adopted-vm",
	}); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
		t.Fatalf("Attach(adopted) = %v, want ErrRuntimeNotFound", err)
	}
	if _, err := restarted.Stop(ctx, "adopted-vm"); err != nil {
		t.Fatalf("Stop(adopted-vm): %v", err)
	}
	waitNoQEMU(t, baseDir, "adopted-vm")
}
