//go:build unix

package device_reclaim

import (
	"context"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

const (
	// defaultReclaimGrace is the grace window between SIGTERM and SIGKILL.
	defaultReclaimGrace = 5 * time.Second
	// killWait is how long a group may take to disappear after SIGKILL.
	killWait = time.Second
)

// InspectOwnedProcessGroup reports what became of the group rec names without
// signaling it. OutcomeStillRunning without an error means the live leader is
// the recorded process and leads its own group.
func InspectOwnedProcessGroup(rec ProcessRecord) (SignalOutcome, error) {
	// Require a complete record of this boot before reading any process.
	if err := rec.Validate(); err != nil {
		return OutcomeStillRunning, err
	}
	bootID, err := CurrentBootID()
	if err != nil {
		return OutcomeStillRunning, err
	}
	if bootID != rec.BootID {
		return OutcomeReusedPID, nil
	}

	// Require the leader to be the process that was recorded.
	liveStart, err := ProcessStartTime(rec.PID)
	if errors.Is(err, syscall.ESRCH) {
		return exitedLeaderOutcome(rec.PGID), nil
	}
	if err != nil {
		return OutcomeStillRunning, err
	}
	if liveStart != rec.StartTimeTicks {
		return OutcomeReusedPID, nil
	}

	// Require it to lead the group that a signal would reach.
	pgid, err := syscall.Getpgid(rec.PID)
	if errors.Is(err, syscall.ESRCH) {
		return exitedLeaderOutcome(rec.PGID), nil
	}
	if err != nil {
		return OutcomeStillRunning, errors.Wrap(err, "read process group")
	}
	if pgid != rec.PID {
		return OutcomeStillRunning, errors.Errorf("process %d moved to group %d", rec.PID, pgid)
	}
	return OutcomeStillRunning, nil
}

// SignalOwnedProcessGroup stops the group rec names with SIGTERM, then SIGKILL
// after grace. It inspects the group right before each signal, so it never
// signals a reused PID, a process from another boot, a group rec's process does
// not lead, or a group whose leader has exited.
func SignalOwnedProcessGroup(ctx context.Context, rec ProcessRecord, grace time.Duration) (SignalOutcome, error) {
	// Ask the group to exit, then end it when it does not.
	if grace <= 0 {
		grace = defaultReclaimGrace
	}
	for _, step := range []struct {
		// sig is the signal to send.
		sig syscall.Signal
		// wait is how long the group may take to exit after it.
		wait time.Duration
	}{{syscall.SIGTERM, grace}, {syscall.SIGKILL, killWait}} {
		outcome, err := InspectOwnedProcessGroup(rec)
		if err != nil || outcome != OutcomeStillRunning {
			return outcome, err
		}
		if err := syscall.Kill(-rec.PGID, step.sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			return OutcomeStillRunning, errors.Wrap(err, "signal process group")
		}
		exited, err := waitGroupExit(ctx, rec.PGID, step.wait)
		if err != nil {
			return OutcomeStillRunning, err
		}
		if exited {
			return OutcomeStopped, nil
		}
	}
	return OutcomeStillRunning, nil
}

// waitGroupExit reports whether every process in pgid exited within wait. The
// caller is not the parent, so no event tells it of an exit.
func waitGroupExit(ctx context.Context, pgid int, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for processGroupAlive(pgid) {
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		//gostyle:timer external
		case <-time.After(25 * time.Millisecond):
		}
	}
	return true, nil
}

// exitedLeaderOutcome tells an exited group from one that outlived its leader.
func exitedLeaderOutcome(pgid int) SignalOutcome {
	if processGroupAlive(pgid) {
		return OutcomeOrphanedGroup
	}
	return OutcomeAlreadyExited
}

// processGroupAlive reports whether any process in pgid still exists. It treats
// a group it may not signal as alive.
func processGroupAlive(pgid int) bool {
	return !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}
