package s4wave_timeline_safety

import (
	"strconv"
	"testing"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	"gotest.tools/v3/assert"
)

// TestVerifyTimelineOriginPositions verifies that the verifier enforces a
// geofence corner and a human keep-out placed at the origin.
func TestVerifyTimelineOriginPositions(t *testing.T) {
	// Hover outside a box whose lower corner is the origin.
	bounds := defaultTestBounds()
	bounds.MinPosition = &s4wave_scene.Vec3{}
	tl := &s4wave_timeline.Timeline{
		Name:         "Origin",
		SafetyBounds: bounds,
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-1", "spatial/drone-1", 1_000_000_000, makeKF(0, -1, 1, 1)),
		},
	}
	assert.Assert(t, VerifyTimeline(tl, VerifyOptions{}).HasKind(ViolationKindGeofence))

	// Hover inside the keep-out of a person standing at the origin.
	tl.SafetyBounds = nil
	report := VerifyTimeline(tl, VerifyOptions{HumanKeepOuts: []HumanKeepOut{
		{ID: "stage-op", RadiusM: 3, Position: &s4wave_scene.Vec3{}},
	}})
	assert.Assert(t, report.HasKind(ViolationKindHumanKeepOut))
}

// TestVerifyTimelineRefusesUnboundedGrid verifies that a span needing too many
// samples is refused instead of filling memory.
func TestVerifyTimelineRefusesUnboundedGrid(t *testing.T) {
	const span = 1 << 24
	tl := &s4wave_timeline.Timeline{Name: "Long", Tracks: []*s4wave_timeline.Track{
		makeSpatialTrack("drone-1", "spatial/drone-1", span, makeKF(0, 0, 1, 0)),
	}}
	report := VerifyTimeline(tl, VerifyOptions{SampleStepNs: 1})
	assert.Assert(t, report.HasKind(ViolationKindInvalidBounds))
	assert.Assert(t, VerifyTimeline(tl, VerifyOptions{SampleStepNs: 1 << 10}).Passed)
}

// BenchmarkVerifyTimeline verifies one track of n one-second clips of four
// keyframes each. Its time grows with n, not with its square.
func BenchmarkVerifyTimeline(b *testing.B) {
	for _, n := range []int{100, 1_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Author back-to-back clips that hold one position.
			trk := makeSpatialTrack("drone-1", "spatial/drone-1", 1e9)
			trk.Clips = trk.Clips[:0]
			for i := range n {
				clip := makeSpatialTrack(strconv.Itoa(i), "spatial/drone-1", 1e9,
					makeKF(0, 0, 2, 0), makeKF(3e8, 0, 2, 0), makeKF(6e8, 0, 2, 0), makeKF(9e8, 0, 2, 0),
				).Clips[0]
				clip.StartNs = uint64(i) * 1e9
				trk.Clips = append(trk.Clips, clip)
			}
			tl := &s4wave_timeline.Timeline{Name: "Show", SafetyBounds: defaultTestBounds(), Tracks: []*s4wave_timeline.Track{trk}}

			// Verify the whole timeline in each iteration.
			for b.Loop() {
				if report := VerifyTimeline(tl, VerifyOptions{}); !report.Passed {
					b.Fatal(report.Summary())
				}
			}
		})
	}
}

// BenchmarkVerifyTimelineKeyframes verifies one clip of n keyframes.
func BenchmarkVerifyTimelineKeyframes(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Author one keyframe per 50 ms at one position.
			kfs := make([]*s4wave_timeline.MotionKeyframe3D, n)
			for i := range kfs {
				kfs[i] = makeKF(uint64(i)*5e7, 0, 2, 0)
			}
			tl := &s4wave_timeline.Timeline{Name: "Show", SafetyBounds: defaultTestBounds(), Tracks: []*s4wave_timeline.Track{
				makeSpatialTrack("drone-1", "spatial/drone-1", uint64(n)*5e7, kfs...),
			}}

			// Verify the whole timeline in each iteration.
			for b.Loop() {
				if report := VerifyTimeline(tl, VerifyOptions{}); !report.Passed {
					b.Fatal(report.Summary())
				}
			}
		})
	}
}
