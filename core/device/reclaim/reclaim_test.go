//go:build unix

package device_reclaim

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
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

// TestReleaseNeverErasesNewerHold races releases of an old hold against a new
// reclaim. The new hold must stay, whichever comes first.
func TestReleaseNeverErasesNewerHold(t *testing.T) {
	holdPath := filepath.Join(t.TempDir(), "host-reclaim.json")
	for range 50 {
		// Save the hold that the releases name.
		old, err := Reclaim(holdPath, "old")
		if err != nil {
			t.Fatal(err)
		}

		// Release it from several callers while another caller reclaims.
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if _, err := Release(holdPath, old.HoldID); err != nil && !errors.Is(err, ErrHoldChanged) {
					t.Error(err)
				}
			})
		}
		newer, err := Reclaim(holdPath, "new")
		wg.Wait()
		if err != nil {
			t.Fatal(err)
		}
		if got := ReadHold(holdPath); !got.Held || got.HoldID != newer.HoldID {
			t.Fatalf("hold = %+v, want %s held", got, newer.HoldID)
		}
	}
}

// TestWatchHold verifies that a watch reports the hold saved before it, each
// later change, and the loss of its directory.
func TestWatchHold(t *testing.T) {
	// Save a hold, then start the watch.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dir := filepath.Join(t.TempDir(), "sub")
	holdPath := filepath.Join(dir, "host-reclaim.json")
	hold, err := Reclaim(holdPath, "watch-test")
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan HoldState, 64)
	done := make(chan error, 1)
	go func() { done <- WatchHold(ctx, holdPath, func(state HoldState) { events <- state }) }()

	// waitFor receives reports until one matches.
	waitFor := func(held bool, holdID string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case state := <-events:
				if state.Held == held && state.HoldID == holdID {
					return
				}
			case <-timeout:
				t.Fatalf("no report of held=%v hold %s", held, holdID)
			}
		}
	}

	// Hear of the saved hold, its release, and a new hold.
	waitFor(true, hold.HoldID)
	if _, err := Release(holdPath, hold.HoldID); err != nil {
		t.Fatal(err)
	}
	waitFor(false, hold.HoldID)
	if hold, err = Reclaim(holdPath, "again"); err != nil {
		t.Fatal(err)
	}
	waitFor(true, hold.HoldID)

	// Lose the directory and require the watch to say so.
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("watch of a moved directory ended without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch of a moved directory kept waiting")
	}
}

// TestStartGate verifies that the gate saves the record before it lets the
// child run, that a refused record keeps the child from running, and that both
// close every descriptor of this process.
func TestStartGate(t *testing.T) {
	valid := ProcessRecord{
		PID: 424242, PGID: 424242, StartTimeTicks: 99, BootID: "boot-1",
		DaemonPID: 4242, DaemonStartTimeTicks: 98, JobKey: "job/1", Owner: "forge-worker",
	}
	noBoot := valid
	noBoot.BootID = ""
	for _, tc := range []struct {
		name string
		rec  ProcessRecord
		want string
	}{
		{"saved", valid, "\x01"},
		{"refused", noBoot, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Give a child its own copy of the read end.
			store := NewProcessStore(t.TempDir())
			gate, err := PrepareStartGate()
			if err != nil {
				t.Fatal(err)
			}
			child := exec.Command("cat")
			child.Stdin = gate.ChildRead
			var got bytes.Buffer
			child.Stdout = &got
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			read, write := gate.ChildRead, gate.parentWrite

			// Save the record, and read what the child received.
			if err := gate.SaveAndRelease(store, tc.rec); (err == nil) != (tc.want != "") {
				t.Fatalf("SaveAndRelease = %v", err)
			}
			if err := child.Wait(); err != nil {
				t.Fatal(err)
			}
			if got.String() != tc.want {
				t.Fatalf("child received %q, want %q", got.String(), tc.want)
			}

			// Require both ends closed here, and the record only if the child ran.
			if !errors.Is(read.Close(), os.ErrClosed) || !errors.Is(write.Close(), os.ErrClosed) {
				t.Fatal("the gate left a descriptor open")
			}
			records, unaccounted, err := store.List()
			if err != nil || len(unaccounted) != 0 || len(records) != len(tc.want) {
				t.Fatalf("List = %v, %v, %v", records, unaccounted, err)
			}
		})
	}
}

// TestProcessRecordValidate verifies that a record must prove whose group it
// names, both when it is written and when it is read.
func TestProcessRecordValidate(t *testing.T) {
	valid := ProcessRecord{PID: 50, PGID: 50, StartTimeTicks: 9, BootID: "boot", DaemonPID: 40, DaemonStartTimeTicks: 8, Owner: "test"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ProcessRecord){
		"every process":    func(r *ProcessRecord) { r.PID, r.PGID = 1, 1 },
		"group one":        func(r *ProcessRecord) { r.PGID = 1 },
		"another group":    func(r *ProcessRecord) { r.PGID = 51 },
		"no start time":    func(r *ProcessRecord) { r.StartTimeTicks = 0 },
		"no boot":          func(r *ProcessRecord) { r.BootID = "" },
		"no daemon":        func(r *ProcessRecord) { r.DaemonPID = 0 },
		"no daemon start":  func(r *ProcessRecord) { r.DaemonStartTimeTicks = 0 },
		"negative process": func(r *ProcessRecord) { r.PID, r.PGID = -5, -5 },
	} {
		t.Run(name, func(t *testing.T) {
			// Refuse to write it.
			rec := valid
			change(&rec)
			store := NewProcessStore(t.TempDir())
			if err := store.Record(rec); err == nil {
				t.Fatal("Record accepted it")
			}

			// Report it as unaccounted when it is on disk anyway.
			data, err := rec.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(store.Dir(), "test-50.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			report, err := ReapTrackedProcesses(t.Context(), store, time.Millisecond)
			if err != nil || len(report.Unaccounted) != 1 {
				t.Fatalf("reap = %+v, %v", report, err)
			}
			if _, err := os.Stat(filepath.Join(store.Dir(), "test-50.json")); err != nil {
				t.Fatalf("reap dropped the record: %v", err)
			}
		})
	}
}

// startGroup starts a process that leads its own group, or joins the group of
// this test, and returns its record under a daemon that has exited.
func startGroup(t *testing.T, setpgid bool) (ProcessRecord, func()) {
	// Start it, and reap it as soon as it exits.
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: setpgid}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})

	// Record it under a daemon start time that no longer matches.
	rec, err := NewProcessRecord(cmd.Process.Pid, "test", "job/1")
	if err != nil {
		t.Fatal(err)
	}
	rec.DaemonStartTimeTicks++
	return rec, func() {
		t.Helper()
		if err := syscall.Kill(rec.PID, 0); err != nil {
			t.Fatalf("process %d was stopped: %v", rec.PID, err)
		}
	}
}

// TestReapSignalsOnlyProvenGroups verifies that a reap stops the group of a dead
// daemon and no process that a record fails to identify.
func TestReapSignalsOnlyProvenGroups(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setpgid bool
		change  func(*ProcessRecord)
		outcome func(ReclaimReport) int
		stopped bool
	}{
		{"dead daemon", true, func(*ProcessRecord) {}, func(r ReclaimReport) int { return len(r.Stopped) }, true},
		{"live daemon", true, func(r *ProcessRecord) { r.DaemonStartTimeTicks-- }, func(r ReclaimReport) int { return len(r.DaemonOwned) }, false},
		{"earlier boot", true, func(r *ProcessRecord) { r.BootID = "earlier" }, func(r ReclaimReport) int { return len(r.DroppedStale) }, false},
		{"reused pid", true, func(r *ProcessRecord) { r.StartTimeTicks++ }, func(r ReclaimReport) int { return len(r.DroppedStale) }, false},
		{"not a leader", false, func(*ProcessRecord) {}, func(r ReclaimReport) int { return len(r.Unaccounted) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Record a live process.
			rec, requireAlive := startGroup(t, tc.setpgid)
			tc.change(&rec)
			store := NewProcessStore(t.TempDir())
			if err := store.Record(rec); err != nil {
				t.Fatal(err)
			}

			// Reap, and require the expected outcome.
			report, err := ReapTrackedProcesses(t.Context(), store, 5*time.Second)
			if err != nil || tc.outcome(report) != 1 {
				t.Fatalf("reap = %+v, %v", report, err)
			}
			if !tc.stopped {
				requireAlive()
			}
		})
	}
}

// TestInspectExitedProcess verifies that an exited process reads as exited, which
// each platform reports in its own way.
func TestInspectExitedProcess(t *testing.T) {
	rec, _ := startGroup(t, true)
	if outcome, err := SignalOwnedProcessGroup(t.Context(), rec, 5*time.Second); err != nil || outcome != OutcomeStopped {
		t.Fatalf("signal = %v, %v", outcome, err)
	}
	if outcome, err := InspectOwnedProcessGroup(rec); err != nil || outcome != OutcomeAlreadyExited {
		t.Fatalf("inspect = %v, %v", outcome, err)
	}
}

// TestInspectOrphanedGroup verifies that a group which outlives its leader is
// reported and not signaled.
func TestInspectOrphanedGroup(t *testing.T) {
	// Start a leader whose child stays in its group, and record the leader.
	cmd := exec.Command("sh", "-c", "sleep 60 & read line")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
	rec, err := NewProcessRecord(cmd.Process.Pid, "test", "job/1")
	if err != nil {
		t.Fatal(err)
	}

	// End the leader only.
	if _, err := stdin.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	outcome, err := SignalOwnedProcessGroup(t.Context(), rec, time.Millisecond)
	if err != nil || outcome != OutcomeOrphanedGroup || !processGroupAlive(rec.PGID) {
		t.Fatalf("signal = %v, %v", outcome, err)
	}
}
