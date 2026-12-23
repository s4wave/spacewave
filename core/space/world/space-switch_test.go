package space_world

import "testing"

// TestSwitchedOn checks which Spaces a per-Space switch covers.
func TestSwitchedOn(t *testing.T) {
	for _, tc := range []struct {
		value, spaceID string
		want           bool
	}{
		{"", "a", false},
		{"", "", false},
		{"off", "a", false},
		{"on", "a", true},
		{"a", "a", true},
		{"b, a", "a", true},
		{"ab", "a", false},
		{"b,", "", false},
	} {
		if got := switchedOn(tc.value, tc.spaceID); got != tc.want {
			t.Errorf("switchedOn(%q, %q) = %v, want %v", tc.value, tc.spaceID, got, tc.want)
		}
	}
}
