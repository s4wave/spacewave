package s4wave_flowgraph

import (
	"slices"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

// TestTrackPortTypeIDs verifies that all spatial timeline and media track port
// type IDs are registered under the track/ prefix.
func TestTrackPortTypeIDs(t *testing.T) {
	// Check every expected track port type ID constant and its membership in
	// TrackPortTypeIDs.
	expected := []string{
		"track/picture",
		"track/pose",
		"track/clock",
		"track/audio",
		"track/control",
		"track/signal",
	}
	assert.Equal(t, ClockTrackPortTypeID, "track/clock")
	assert.Equal(t, AudioTrackPortTypeID, "track/audio")
	assert.Equal(t, ControlTrackPortTypeID, "track/control")
	assert.Equal(t, SignalTrackPortTypeID, "track/signal")
	for _, id := range expected {
		assert.Assert(t, strings.HasPrefix(id, "track/"))
		assert.Assert(t, slices.Contains(TrackPortTypeIDs, id))
	}
}
