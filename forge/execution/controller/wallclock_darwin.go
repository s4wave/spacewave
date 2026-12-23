//go:build darwin

package execution_controller

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// cancelEventIdent identifies the user event triggered when the context ends.
	cancelEventIdent = 1
	// deadlineEventIdent identifies the continuous-time deadline timer.
	deadlineEventIdent = 2
	// maxContinuousWait bounds one kernel timer. A later deadline, which a peer
	// may place centuries away, takes several.
	maxContinuousWait = 24 * time.Hour
)

// waitWallClock blocks until the wall clock reaches deadline, and reports false
// if ctx ends first. A deadline that passes while the system sleeps is reported
// on wake. It falls back to waitTimer if the kernel wait is unavailable.
func waitWallClock(ctx context.Context, deadline time.Time) bool {
	reached, err := waitContinuous(ctx, deadline)
	if err != nil {
		return waitTimer(ctx, deadline)
	}
	return reached
}

// waitContinuous waits for deadline on a kernel timer that keeps counting while
// the system sleeps, unlike a Go timer. It holds one OS thread while it waits.
func waitContinuous(ctx context.Context, deadline time.Time) (bool, error) {
	// Return at once for an ended context or a passed deadline.
	if ctx.Err() != nil {
		return false, nil
	}
	if untilWallClock(deadline) <= 0 {
		return true, nil
	}

	// Open a queue for the deadline and the end of ctx.
	kq, err := unix.Kqueue()
	if err != nil {
		return false, err
	}
	defer unix.Close(kq)
	unix.CloseOnExec(kq)

	// Register the user event that reports the end of ctx.
	register := []unix.Kevent_t{{
		Ident:  cancelEventIdent,
		Filter: unix.EVFILT_USER,
		Flags:  unix.EV_ADD | unix.EV_CLEAR,
	}}
	if err := applyKevents(kq, register); err != nil {
		return false, err
	}

	// Trigger the user event when ctx ends, and join the callback before the
	// queue closes so it never writes to a reused descriptor.
	triggered := make(chan struct{})
	stopTrigger := context.AfterFunc(ctx, func() {
		defer close(triggered)
		trigger := []unix.Kevent_t{{
			Ident:  cancelEventIdent,
			Filter: unix.EVFILT_USER,
			Fflags: unix.NOTE_TRIGGER,
		}}
		_ = applyKevents(kq, trigger)
	})
	defer func() {
		if !stopTrigger() {
			<-triggered
		}
	}()

	// Arm the timer for the time left and block until it or the user event
	// fires. The wall clock decides, so a clock that stepped back waits again.
	// NOTE_CRITICAL keeps power saving from delaying the timer, since the fence
	// has only ClaimClockSkew to spare.
	events := make([]unix.Kevent_t, 1)
	for ctx.Err() == nil {
		remaining := untilWallClock(deadline)
		if remaining <= 0 {
			return true, nil
		}
		timer := []unix.Kevent_t{{
			Ident:  deadlineEventIdent,
			Filter: unix.EVFILT_TIMER,
			Flags:  unix.EV_ADD | unix.EV_ONESHOT,
			Fflags: unix.NOTE_MACH_CONTINUOUS_TIME | unix.NOTE_CRITICAL,
			Data:   continuousDelay(remaining),
		}}
		n, err := unix.Kevent(kq, timer, events, nil)
		if err != nil && err != unix.EINTR {
			return false, err
		}
		if err == nil && n > 0 && events[0].Flags&unix.EV_ERROR != 0 {
			return false, unix.Errno(events[0].Data)
		}
	}
	return false, nil
}

// continuousDelay returns the kernel timer's delay in milliseconds for a positive
// remaining time. It rounds up so the timer never fires early, and is always
// positive: the kernel fires a negative delay at once, which would spin the wait.
func continuousDelay(remaining time.Duration) int64 {
	return int64((min(remaining, maxContinuousWait)-1)/time.Millisecond) + 1
}

// applyKevents applies changes to kq without waiting for events. It retries an
// interrupted call, which may not have applied them. Every change passed here is
// safe to apply twice.
func applyKevents(kq int, changes []unix.Kevent_t) error {
	for {
		if _, err := unix.Kevent(kq, changes, nil, nil); err != unix.EINTR {
			return err
		}
	}
}
