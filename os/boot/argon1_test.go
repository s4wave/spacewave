package boot

import "testing"

func TestArgon1FanSpeed(t *testing.T) {
	// Stepping up crosses each threshold immediately.
	if got := argon1FanSpeed(45, 0); got != 0 {
		t.Fatalf("45C from 0%% = %d, want 0", got)
	}
	if got := argon1FanSpeed(55, 0); got != 10 {
		t.Fatalf("55C from 0%% = %d, want 10", got)
	}
	if got := argon1FanSpeed(60, 10); got != 55 {
		t.Fatalf("60C from 10%% = %d, want 55", got)
	}
	if got := argon1FanSpeed(65, 55); got != 100 {
		t.Fatalf("65C from 55%% = %d, want 100", got)
	}

	// Hysteresis holds the current speed within 3C below the threshold.
	if got := argon1FanSpeed(63, 100); got != 100 {
		t.Fatalf("63C from 100%% = %d, want 100 (hysteresis)", got)
	}
	if got := argon1FanSpeed(61, 100); got != 55 {
		t.Fatalf("61C from 100%% = %d, want 55", got)
	}
	if got := argon1FanSpeed(50, 10); got != 0 {
		t.Fatalf("50C from 10%% = %d, want 0", got)
	}
}
