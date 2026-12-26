//go:build unix

package device_reclaim

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestHoldReclaimReleaseAndUniqueID verifies that each Reclaim writes a fresh
// unique HoldID, Release fences on expectedHoldID, and missing files read as
// available.
func TestHoldReclaimReleaseAndUniqueID(t *testing.T) {
	// Missing file starts available.
	holdPath := filepath.Join(t.TempDir(), "host-reclaim.json")
	if got := ReadHold(holdPath); got.Held || got.Damaged {
		t.Fatalf("missing hold = %+v, want available", got)
	}

	// First reclaim writes a unique hold ID and persists across reads.
	h1, err := Reclaim(holdPath, "gaming")
	if err != nil {
		t.Fatalf("Reclaim 1: %v", err)
	}
	if !h1.Held || h1.HoldID == "" || h1.Reason != "gaming" {
		t.Fatalf("hold 1 = %+v", h1)
	}
	if got := ReadHold(holdPath); !got.Held || got.HoldID != h1.HoldID || got.Reason != "gaming" {
		t.Fatalf("readback 1 = %+v", got)
	}

	// Release with wrong expectedHoldID fails with ErrHoldChanged.
	if _, err := Release(holdPath, "stale-id"); !errors.Is(err, ErrHoldChanged) {
		t.Fatalf("stale release = %v, want ErrHoldChanged", err)
	}
	if !ReadHold(holdPath).Held {
		t.Fatal("stale release cleared hold")
	}

	// Matching release clears the hold; a subsequent reclaim gets a new HoldID.
	if _, err := Release(holdPath, h1.HoldID); err != nil {
		t.Fatalf("Release 1: %v", err)
	}
	if got := ReadHold(holdPath); got.Held {
		t.Fatalf("after release = %+v, want Held=false", got)
	}
	h2, err := Reclaim(holdPath, "second")
	if err != nil {
		t.Fatalf("Reclaim 2: %v", err)
	}
	if !h2.Held || h2.HoldID == "" || h2.HoldID == h1.HoldID {
		t.Fatalf("hold 2 ID = %q, want distinct from %q", h2.HoldID, h1.HoldID)
	}
}

// TestHoldDamagedFileFailsClosed verifies that empty, truncated, malformed, or
// incomplete hold files always fail closed to Held=true with Damaged=true.
func TestHoldDamagedFileFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "truncated json", body: `{"held":false`},
		{name: "non-object", body: "[]"},
		{name: "missing held field", body: `{"hold_id":"abc"}`},
		{name: "held missing hold_id", body: `{"held":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host-reclaim.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			got := ReadHold(path)
			if !got.Held || !got.Damaged || got.DamageError == "" {
				t.Fatalf("damaged %s = %+v, want Held=true Damaged=true", tc.name, got)
			}
		})
	}
}

// TestWatchHoldNotifiesOnReclaimAndRelease verifies fsnotify delivery without
// polling.
func TestWatchHoldNotifiesOnReclaimAndRelease(t *testing.T) {
	// Start WatchHold on a temp hold path.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	holdPath := filepath.Join(t.TempDir(), "sub", "host-reclaim.json")
	events := make(chan HoldState, 16)
	done := make(chan error, 1)
	go func() {
		done <- WatchHold(ctx, holdPath, func(st HoldState) {
			events <- st
		})
	}()
	// Wait briefly for fsnotify watcher directory creation.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Dir(holdPath)); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Reclaim and wait for a Held=true notification.
	h, err := Reclaim(holdPath, "watch-test")
	if err != nil {
		t.Fatal(err)
	}
	waitFor := func(wantHeld bool) {
		t.Helper()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case ev := <-events:
				if ev.Held == wantHeld {
					return
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for Held=%v", wantHeld)
			}
		}
	}
	waitFor(true)

	// Release and wait for a Held=false notification.
	if _, err := Release(holdPath, h.HoldID); err != nil {
		t.Fatal(err)
	}
	waitFor(false)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("WatchHold exit: %v", err)
	}
}

// TestStartGatePersistsRecordBeforeChildExecutes verifies that StartGate writes
// the ProcessRecord before releasing the child pipe, and Abort prevents execution.
func TestStartGatePersistsRecordBeforeChildExecutes(t *testing.T) {
	// Prepare a store and gate; verify the record exists once SaveAndRelease runs.
	store := NewProcessStore(t.TempDir())
	gate, err := PrepareStartGate()
	if err != nil {
		t.Fatal(err)
	}
	rec := ProcessRecord{
		PID: 424242, PGID: 424242, StartTimeTicks: 99, BootID: "boot-1",
		DaemonPID: os.Getpid(), JobKey: "job/1", Owner: "forge-worker",
	}
	done := make(chan byte, 1)
	go func() {
		buf := make([]byte, 1)
		n, _ := gate.ChildRead.Read(buf)
		_ = gate.ChildRead.Close()
		if n == 1 {
			done <- buf[0]
		} else {
			done <- 0
		}
	}()
	if err := gate.SaveAndRelease(store, rec); err != nil {
		t.Fatal(err)
	}
	if b := <-done; b != 1 {
		t.Fatalf("child gate byte = %d, want 1", b)
	}
	listed, err := store.List()
	if err != nil || len(listed) != 1 || listed[0].PID != rec.PID {
		t.Fatalf("store.List = (%+v, %v), want 1 record for PID %d", listed, err, rec.PID)
	}

	// Verify Abort delivers EOF (0 bytes) so the child exits without executing.
	gate2, err := PrepareStartGate()
	if err != nil {
		t.Fatal(err)
	}
	gate2.Abort()
	buf := make([]byte, 1)
	if n, _ := gate2.ChildRead.Read(buf); n != 0 {
		t.Fatalf("aborted gate read %d bytes, want 0", n)
	}
}

// TestSignalOwnedProcessGroupGuardsBootIDAndStartTime verifies that owned
// process groups are stopped while mismatched BootID or StartTimeTicks records
// never signal a live process.
func TestSignalOwnedProcessGroupGuardsBootIDAndStartTime(t *testing.T) {
	// Launch a benign sleeping process in its own process group.
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()
	pid := cmd.Process.Pid
	bootID, err := CurrentBootID()
	if err != nil {
		t.Fatalf("CurrentBootID: %v", err)
	}
	startTicks, err := ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime: %v", err)
	}

	// Mismatched BootID (previous boot) must NOT signal the live process.
	outcome, err := SignalOwnedProcessGroup(t.Context(), ProcessRecord{
		PID: pid, PGID: pid, StartTimeTicks: startTicks, BootID: "earlier-boot-id",
		Owner: "test", JobKey: "job/stale-boot",
	}, 200*time.Millisecond)
	if err != nil || outcome != OutcomeReusedPID {
		t.Fatalf("mismatched boot = (%v, %v), want OutcomeReusedPID", outcome, err)
	}
	if !processGroupAlive(pid) {
		t.Fatal("mismatched boot ID signaled live process")
	}

	// Mismatched StartTimeTicks (reused PID) must NOT signal the live process.
	outcome, err = SignalOwnedProcessGroup(t.Context(), ProcessRecord{
		PID: pid, PGID: pid, StartTimeTicks: startTicks + 12345, BootID: bootID,
		Owner: "test", JobKey: "job/reused-pid",
	}, 200*time.Millisecond)
	if err != nil || outcome != OutcomeReusedPID {
		t.Fatalf("mismatched start time = (%v, %v), want OutcomeReusedPID", outcome, err)
	}
	if !processGroupAlive(pid) {
		t.Fatal("mismatched start time signaled live process")
	}

	// Matching BootID and StartTimeTicks cleanly stops the owned process group.
	store := NewProcessStore(t.TempDir())
	rec := ProcessRecord{
		PID: pid, PGID: pid, StartTimeTicks: startTicks, BootID: bootID,
		DaemonPID: os.Getpid(), Owner: "forge-worker", JobKey: "job/live",
	}
	if err := store.Record(rec); err != nil {
		t.Fatal(err)
	}
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		_ = cmd.Wait()
	}()
	report, err := ReapTrackedProcesses(t.Context(), store, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("ReapTrackedProcesses: %v", err)
	}
	<-waitDone
	if !report.Free() || len(report.Stopped) != 1 {
		t.Fatalf("reap report = %+v, want Free with 1 stopped", report)
	}
	remaining, err := store.List()
	if err != nil || len(remaining) != 0 {
		t.Fatalf("remaining records = (%+v, %v), want empty", remaining, err)
	}
}
