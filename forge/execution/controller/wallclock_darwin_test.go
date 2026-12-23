//go:build darwin

package execution_controller

import (
	"context"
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

// TestWaitContinuousStopsWithContext requires a blocked kernel wait to end when
// its context does, and an ended context to win over a passed deadline.
func TestWaitContinuousStopsWithContext(t *testing.T) {
	// Cancel a wait that is blocked on a distant deadline.
	ctx, cancel := context.WithCancel(t.Context())
	stop := time.AfterFunc(50*time.Millisecond, cancel)
	defer stop.Stop()
	defer cancel()
	start := time.Now()
	if reached, err := waitContinuous(ctx, start.Add(time.Hour)); reached || err != nil {
		t.Fatalf("canceled wait = %v, %v, want not reached", reached, err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("canceled wait took %s", elapsed)
	}

	// Require the ended context to report no deadline.
	if reached, err := waitContinuous(ctx, start.Add(-time.Hour)); reached || err != nil {
		t.Fatalf("wait after cancel = %v, %v, want not reached", reached, err)
	}
}
