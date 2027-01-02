package pluginids

import (
	"slices"
	"testing"
)

// TestMissingDeduplicatesInput verifies Missing returns each absent plugin ID
// at most once while preserving first-seen order.
func TestMissingDeduplicatesInput(t *testing.T) {
	got := Missing([]string{"alpha"}, []string{"beta", "beta", "gamma", "alpha", "gamma"})
	want := []string{"beta", "gamma"}
	if !slices.Equal(got, want) {
		t.Fatalf("Missing returned %v, want %v", got, want)
	}
}
