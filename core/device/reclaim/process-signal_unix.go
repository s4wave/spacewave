//go:build unix

package device_reclaim

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// defaultReclaimGrace is the grace window between SIGTERM and SIGKILL.
const defaultReclaimGrace = 5 * time.Second

// SignalOwnedProcessGroup verifies BootID and leader StartTimeTicks adjacent to
// signaling so Spacewave never signals a reused PID, a process from a previous
// boot, or an orphaned group whose leader has already exited.
func SignalOwnedProcessGroup(ctx context.Context, rec ProcessRecord, grace time.Duration) (SignalOutcome, error) {
	// Require a matching current boot ID before inspecting or signaling any PID.
	if rec.PID <= 0 || rec.PGID <= 0 || rec.BootID == "" || rec.StartTimeTicks <= 0 {
		return OutcomeReusedPID, nil
	}
	bootID, err := CurrentBootID()
	if err != nil {
		return OutcomeStillRunning, err
	}
	if bootID != rec.BootID {
		return OutcomeReusedPID, nil
	}

	// Verify the process group leader's live start time right before SIGTERM.
	outcome, alive, err := verifyOwnedLeader(rec)
	if err != nil || !alive {
		return outcome, err
	}
	if err := syscall.Kill(-rec.PGID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return OutcomeStillRunning, err
	}

	// Wait up to grace for the process group to exit cleanly.
	if grace <= 0 {
		grace = defaultReclaimGrace
	}
	deadline := time.Now().Add(grace)
	for {
		if !processGroupAlive(rec.PGID) {
			return OutcomeStopped, nil
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return OutcomeStillRunning, ctx.Err()
		//gostyle:timer external
		case <-time.After(25 * time.Millisecond):
		}
	}

	// Re-verify BootID and leader StartTimeTicks immediately before SIGKILL.
	bootNow, err := CurrentBootID()
	if err != nil {
		return OutcomeStillRunning, err
	}
	if bootNow != rec.BootID {
		return OutcomeReusedPID, nil
	}
	outcome, alive, err = verifyOwnedLeader(rec)
	if err != nil || !alive {
		return outcome, err
	}
	if err := syscall.Kill(-rec.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return OutcomeStillRunning, err
	}

	// Confirm the process group exited after SIGKILL.
	killDeadline := time.Now().Add(time.Second)
	for time.Now().Before(killDeadline) {
		if !processGroupAlive(rec.PGID) {
			return OutcomeStopped, nil
		}
		select {
		case <-ctx.Done():
			return OutcomeStillRunning, ctx.Err()
		//gostyle:timer external
		case <-time.After(20 * time.Millisecond):
		}
	}
	return OutcomeStillRunning, nil
}

// verifyOwnedLeader checks whether rec.PID is still alive with the exact
// recorded StartTimeTicks. If the leader is gone but its PGID still has live
// members, it returns OutcomeOrphanedGroup without signaling.
func verifyOwnedLeader(rec ProcessRecord) (SignalOutcome, bool, error) {
	// Compare live leader start time against rec, classifying exited leaders safely.
	liveStart, err := ProcessStartTime(rec.PID)
	if errors.Is(err, syscall.ESRCH) {
		if processGroupAlive(rec.PGID) {
			return OutcomeOrphanedGroup, false, nil
		}
		return OutcomeAlreadyExited, false, nil
	}
	if err != nil {
		return OutcomeStillRunning, false, err
	}
	if liveStart != rec.StartTimeTicks {
		return OutcomeReusedPID, false, nil
	}
	return 0, true, nil
}

// processGroupAlive reports whether any process in pgid still exists.
func processGroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ReapTrackedProcesses stops every verified owned process group in store and
// returns a ReclaimReport describing what stopped, what was dropped as stale,
// and what remains running or orphaned.
func ReapTrackedProcesses(ctx context.Context, store *ProcessStore, grace time.Duration) (ReclaimReport, error) {
	// List all persisted process group records in the store.
	records, err := store.List()
	if err != nil {
		return ReclaimReport{}, err
	}
	var report ReclaimReport
	for _, rec := range records {
		outcome, sigErr := SignalOwnedProcessGroup(ctx, rec, grace)
		if sigErr != nil && ctx.Err() != nil {
			report.StillRunning = append(report.StillRunning, rec)
			return report, ctx.Err()
		}
		switch outcome {
		case OutcomeStopped, OutcomeAlreadyExited:
			_ = store.Remove(rec.Owner, rec.PID)
			report.Stopped = append(report.Stopped, rec)
		case OutcomeReusedPID:
			_ = store.Remove(rec.Owner, rec.PID)
			report.DroppedStale = append(report.DroppedStale, rec)
		case OutcomeOrphanedGroup:
			report.OrphanedGroups = append(report.OrphanedGroups, rec)
		default:
			report.StillRunning = append(report.StillRunning, rec)
		}
	}
	return report, nil
}
