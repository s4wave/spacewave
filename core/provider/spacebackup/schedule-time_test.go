package provider_spacebackup

import (
	"testing"
	"time"
)

// TestParseScheduleTimeOfDay checks strict 24-hour HH:MM parsing and error cases.
func TestParseScheduleTimeOfDay(t *testing.T) {
	// Verify valid boundary and ordinary times.
	for _, tc := range []struct {
		raw        string
		wantHour   int
		wantMinute int
	}{
		{"00:00", 0, 0},
		{"02:00", 2, 0},
		{"09:05", 9, 5},
		{"13:45", 13, 45},
		{"23:59", 23, 59},
	} {
		h, m, err := ParseScheduleTimeOfDay(tc.raw)
		if err != nil {
			t.Fatalf("ParseScheduleTimeOfDay(%q): unexpected error: %v", tc.raw, err)
		}
		if h != tc.wantHour || m != tc.wantMinute {
			t.Fatalf("ParseScheduleTimeOfDay(%q) = (%d, %d), want (%d, %d)", tc.raw, h, m, tc.wantHour, tc.wantMinute)
		}
	}

	// Verify malformed and out-of-range values are rejected.
	for _, raw := range []string{
		"",
		"2:00",
		"02:0",
		"24:00",
		"23:60",
		"-1:00",
		"+2:00",
		"02:00:00",
		"02-00",
		"ab:cd",
		"off",
	} {
		if _, _, err := ParseScheduleTimeOfDay(raw); err == nil {
			t.Fatalf("ParseScheduleTimeOfDay(%q): want error, got nil", raw)
		}
	}
}

// TestNextTimeOfDay checks today, exact-match, tomorrow and DST transitions.
func TestNextTimeOfDay(t *testing.T) {
	// Load a timezone with DST transitions for deterministic wall-clock checks.
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}

	// Before HH:MM today schedules today; at or after HH:MM schedules tomorrow.
	cases := []struct {
		name string
		now  time.Time
		h, m int
		want time.Time
	}{
		{
			name: "before today",
			now:  time.Date(2026, 3, 7, 1, 30, 0, 0, loc),
			h:    2, m: 0,
			want: time.Date(2026, 3, 7, 2, 0, 0, 0, loc),
		},
		{
			name: "exact match moves to tomorrow",
			now:  time.Date(2026, 3, 7, 2, 0, 0, 0, loc),
			h:    2, m: 0,
			want: time.Date(2026, 3, 8, 2, 0, 0, 0, loc),
		},
		{
			name: "after today moves to tomorrow",
			now:  time.Date(2026, 3, 7, 10, 15, 0, 0, loc),
			h:    2, m: 0,
			want: time.Date(2026, 3, 8, 2, 0, 0, 0, loc),
		},
		{
			name: "spring forward preserves wall-clock 04:00",
			now:  time.Date(2026, 3, 7, 10, 0, 0, 0, loc),
			h:    4, m: 0,
			want: time.Date(2026, 3, 8, 4, 0, 0, 0, loc),
		},
		{
			name: "fall back preserves wall-clock 04:00",
			now:  time.Date(2026, 10, 31, 10, 0, 0, 0, loc),
			h:    4, m: 0,
			want: time.Date(2026, 11, 1, 4, 0, 0, 0, loc),
		},
	}
	for _, tc := range cases {
		got := NextTimeOfDay(tc.now, tc.h, tc.m)
		if !got.Equal(tc.want) {
			t.Fatalf("%s: NextTimeOfDay(%v, %02d:%02d) = %v, want %v", tc.name, tc.now, tc.h, tc.m, got, tc.want)
		}
		if !got.After(tc.now) {
			t.Fatalf("%s: %v is not strictly after %v", tc.name, got, tc.now)
		}
	}

	// Verify spring-forward elapsed duration is 23h and fall-back is 25h.
	springStart := time.Date(2026, 3, 7, 4, 0, 0, 0, loc)
	if d := NextTimeOfDay(springStart, 4, 0).Sub(springStart); d != 23*time.Hour {
		t.Fatalf("spring-forward delta = %v, want 23h", d)
	}
	fallStart := time.Date(2026, 10, 31, 4, 0, 0, 0, loc)
	if d := NextTimeOfDay(fallStart, 4, 0).Sub(fallStart); d != 25*time.Hour {
		t.Fatalf("fall-back delta = %v, want 25h", d)
	}
}
