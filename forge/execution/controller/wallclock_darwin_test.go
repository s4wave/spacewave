//go:build darwin

package execution_controller

import (
	"context"
	"math"
	"testing"
	"time"
)

// TestWaitContinuousReachesDeadline requires the kernel wait to end at the wall
// clock deadline, including for a deadline that carries a monotonic reading.
func TestWaitContinuousReachesDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{"future", 50 * time.Millisecond},
		{"rounds up to a millisecond", 100 * time.Microsecond},
		{"passed", -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Bound the wait so a lost timer event fails instead of hanging.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			deadline := time.Now().Add(tc.delay)
			reached, err := waitContinuous(ctx, deadline)
			if err != nil || !reached {
				t.Fatalf("wait = %v, %v, want reached", reached, err)
			}
			if left := untilWallClock(deadline); left > 0 {
				t.Fatalf("wait ended %s before its deadline", left)
			}
		})
	}
}

// TestContinuousDelay requires a kernel delay that is rounded up, bounded and
// positive for every time left, including one that overflows when rounded.
func TestContinuousDelay(t *testing.T) {
	for _, tc := range []struct {
		remaining time.Duration
		want      int64
	}{
		{1, 1},
		{time.Millisecond, 1},
		{time.Millisecond + 1, 2},
		{maxContinuousWait, maxContinuousWait.Milliseconds()},
		{math.MaxInt64, maxContinuousWait.Milliseconds()},
	} {
		if got := continuousDelay(tc.remaining); got != tc.want {
			t.Errorf("delay for %s = %d ms, want %d", tc.remaining, got, tc.want)
		}
	}
}

// TestWaitContinuousStopsWithContext requires a blocked kernel wait to end when
// its context does, and an ended context to win over a passed deadline.
func TestWaitContinuousStopsWithContext(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline time.Time
	}{
		{"distant deadline", time.Now().Add(time.Hour)},
		{"deadline past the range of a duration", time.Date(2500, time.January, 1, 0, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Cancel the wait once it has had time to block.
			const delay = 50 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			start := time.Now()
			stop := time.AfterFunc(delay, cancel)
			defer stop.Stop()
			if reached, err := waitContinuous(ctx, tc.deadline); reached || err != nil {
				t.Fatalf("canceled wait = %v, %v, want not reached", reached, err)
			}

			// Require the cancellation, and nothing earlier, to end the wait.
			if elapsed := time.Since(start); elapsed < delay || elapsed > 10*time.Second {
				t.Fatalf("canceled wait took %s", elapsed)
			}

			// Require the ended context to report no deadline.
			if reached, err := waitContinuous(ctx, start.Add(-time.Hour)); reached || err != nil {
				t.Fatalf("wait after cancel = %v, %v, want not reached", reached, err)
			}
		})
	}
}
