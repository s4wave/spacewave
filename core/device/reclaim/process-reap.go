//go:build !js

package device_reclaim

import (
	"context"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

// InspectTrackedProcesses reports what became of each recorded process group.
// It signals none and keeps every record.
func InspectTrackedProcesses(store *ProcessStore) (ReclaimReport, error) {
	return visitTrackedProcesses(store, func(rec ProcessRecord) (SignalOutcome, error) {
		return InspectOwnedProcessGroup(rec)
	})
}

// ReapTrackedProcesses stops each recorded process group whose daemon is gone.
// It leaves the groups of a live daemon to that daemon, which stops the
// controllers of a job before its processes. It drops the records of groups that
// have exited.
func ReapTrackedProcesses(ctx context.Context, store *ProcessStore, grace time.Duration) (ReclaimReport, error) {
	// Stop the groups in turn, and signal no more of them once ctx ends.
	report, err := visitTrackedProcesses(store, func(rec ProcessRecord) (SignalOutcome, error) {
		if err := ctx.Err(); err != nil {
			return OutcomeStillRunning, err
		}
		return SignalOwnedProcessGroup(ctx, rec, grace)
	})
	if err != nil {
		return report, err
	}

	// Forget the groups that are gone. A record that stays is checked again.
	for _, gone := range [][]ProcessRecord{report.Stopped, report.DroppedStale} {
		for _, rec := range gone {
			if err := store.Remove(rec.Owner, rec.PID); err != nil {
				return report, errors.Wrap(err, "remove process record")
			}
		}
	}
	return report, ctx.Err()
}

// visitTrackedProcesses sorts each record of store into a report by the outcome
// of visit, which it skips for the group of a live daemon.
func visitTrackedProcesses(store *ProcessStore, visit func(ProcessRecord) (SignalOutcome, error)) (ReclaimReport, error) {
	// Read the records, keeping those that prove nothing in the report.
	records, unaccounted, err := store.List()
	report := ReclaimReport{Unaccounted: unaccounted}
	if err != nil {
		return report, err
	}

	// Sort each record by what became of its group.
	for _, rec := range records {
		owned, err := daemonAlive(rec)
		if err == nil && owned {
			report.DaemonOwned = append(report.DaemonOwned, rec)
			continue
		}
		var outcome SignalOutcome
		if err == nil {
			outcome, err = visit(rec)
		}
		if err != nil {
			report.Unaccounted = append(report.Unaccounted, UnaccountedRecord{Name: recordName(rec.Owner, rec.PID), Reason: err.Error()})
			continue
		}
		switch outcome {
		case OutcomeStopped, OutcomeAlreadyExited:
			report.Stopped = append(report.Stopped, rec)
		case OutcomeReusedPID:
			report.DroppedStale = append(report.DroppedStale, rec)
		case OutcomeOrphanedGroup:
			report.OrphanedGroups = append(report.OrphanedGroups, rec)
		default:
			report.StillRunning = append(report.StillRunning, rec)
		}
	}
	return report, nil
}

// daemonAlive reports whether the daemon that recorded rec still runs.
func daemonAlive(rec ProcessRecord) (bool, error) {
	// A daemon of an earlier boot is gone.
	bootID, err := CurrentBootID()
	if err != nil {
		return false, err
	}
	if bootID != rec.BootID {
		return false, nil
	}

	// Tell the daemon from a later process with its PID.
	start, err := ProcessStartTime(rec.DaemonPID)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, errors.Wrap(err, "read daemon start time")
	}
	return start == rec.DaemonStartTimeTicks, nil
}
