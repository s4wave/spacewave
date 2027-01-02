package s4wave_timeline_dronesim

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// TestSwarmClockReachesDronesAfterRefusal verifies that a drone latched in ESTOP
// does not keep the clock from the drones after it, whose watchdogs need it.
func TestSwarmClockReachesDronesAfterRefusal(t *testing.T) {
	const ts = 500_000_000
	for name, apply := range map[string]func(*Swarm) error{
		"sample": func(s *Swarm) error {
			return s.ApplyClockSample(s4wave_timeline_runner.ClockSyncSample{
				RunState:   s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
				TimelineNs: ts,
			})
		},
		"broadcast": func(s *Swarm) error {
			return s.ApplyClockBroadcast(ClockBroadcastFrame{
				RunState:   s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
				TimelineNs: ts,
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Latch the first of 20 drones.
			swarm, err := NewSwarm(SwarmConfig{Timeline: build20DroneTimeline(1_000_000_000), DroneCount: 20})
			assert.NilError(t, err)
			swarm.Drones()[0].Interlock.EStop("test")

			// Report its refusal and still move every other drone.
			assert.ErrorIs(t, apply(swarm), s4wave_timeline_safety.ErrInterlockEStopLatched)
			for _, d := range swarm.Drones()[1:] {
				assert.Equal(t, d.Interlock.Mode(), s4wave_timeline_safety.InterlockModeActive, d.ID)
				assert.Equal(t, d.Interlock.ActiveSetpoint().TimelineNs, uint64(ts), d.ID)
			}
		})
	}
}

// TestOnboardCurveCacheOverlapMatchesEvaluateTrack verifies that the cache picks
// the clip the verifier checked where two clips overlap.
func TestOnboardCurveCacheOverlapMatchesEvaluateTrack(t *testing.T) {
	// List the later-starting clip first.
	trk := build20DroneTimeline(1_000_000_000).GetTracks()[0]
	first := trk.GetClips()[0].CloneVT()
	first.Id, first.StartNs = "first", 400_000_000
	trk.Clips = append(trk.Clips[:0:0], first, trk.GetClips()[0])

	// Evaluate both inside the overlap.
	cache, err := CompileOnboardCurveCache(trk)
	assert.NilError(t, err)
	want, ok := s4wave_timeline_safety.EvaluateTrack(trk, 600_000_000)
	assert.Assert(t, ok)
	got, ok := cache.Evaluate(600_000_000)
	assert.Assert(t, ok)
	assert.Equal(t, got.ClipID, want.ClipID)
}

// TestSwarmPersistsBoundsInsideDir verifies that an authored track ID cannot
// name a file outside the bounds directory.
func TestSwarmPersistsBoundsInsideDir(t *testing.T) {
	// Author a track ID that climbs out of the directory.
	root := t.TempDir()
	tl := build20DroneTimeline(1_000_000_000)
	tl.GetTracks()[0].Id = "../escaped"
	_, err := NewSwarm(SwarmConfig{Timeline: tl, DroneCount: 20, BoundsPersistDir: filepath.Join(root, "bounds")})
	assert.NilError(t, err)

	// Find every drone's bounds inside it.
	outside, err := os.ReadDir(root)
	assert.NilError(t, err)
	assert.Equal(t, len(outside), 1)
	inside, err := os.ReadDir(filepath.Join(root, "bounds"))
	assert.NilError(t, err)
	assert.Equal(t, len(inside), 20)
}

// TestConfigTickIntervalBounded verifies that a tick interval past the longest
// Duration stays positive, which a ticker requires.
func TestConfigTickIntervalBounded(t *testing.T) {
	conf := &Config{TickIntervalMs: math.MaxInt64/1_000_000 + 1}
	assert.Assert(t, conf.TickInterval() > 0)
}
