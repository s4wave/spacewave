package s4wave_timeline_safety

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"gotest.tools/v3/assert"
)

// TestTrackSweepMatchesEvaluateTrack verifies that a sweep over overlapping,
// unordered and keyframeless clips gives the samples of EvaluateTrack.
func TestTrackSweepMatchesEvaluateTrack(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		// Author clips with random spans, one in four without keyframes.
		trk := makeSpatialTrack("drone-1", "spatial/drone-1", 1)
		trk.Clips = trk.Clips[:0]
		for i := range 12 {
			clip := makeSpatialTrack(strconv.Itoa(i), "spatial/drone-1", rng.Uint64N(40)).Clips[0]
			clip.StartNs = rng.Uint64N(100)
			if rng.IntN(4) != 0 {
				clip.GetSpatial().GetCurve().Keyframes = append(clip.GetSpatial().GetCurve().Keyframes,
					makeKF(0, rng.Float64(), 1, 0), makeKF(20, rng.Float64(), 2, 0))
			}
			trk.Clips = append(trk.Clips, clip)
		}

		// Compare both at ascending times with gaps.
		sweep := newTrackSweep(trk)
		for ts := uint64(0); ts < 160; ts += 1 + rng.Uint64N(3) {
			want, wantOK := EvaluateTrack(trk, ts)
			got, ok := sweep.at(ts)
			assert.Equal(t, ok, wantOK, "time %d", ts)
			assert.Equal(t, got, want, "time %d", ts)
		}
	}
}
