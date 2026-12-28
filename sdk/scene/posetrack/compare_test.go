package s4wave_posetrack

import (
	"math"
	"strings"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
)

// TestSourceMultiObservationRoundTrip verifies that a pose track emits both
// competing tracker observations and a separate linked estimate in one unit
// without collapsing them into a single pose per frame.
func TestSourceMultiObservationRoundTrip(t *testing.T) {
	// Publish two raw observations and one separate estimate for the same frame.
	source := NewSource(KeyframeInterval)
	t1 := time.UnixMilli(1000).UTC()
	t2 := time.UnixMilli(1200).UTC()
	source.Publish(
		&Pose{
			FrameKey:       "frame/rover",
			Source:         "tracker/camera",
			Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.6}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt:     timestamp.New(t1),
			Confidence:     new(0.90),
			CalibrationRev: "cal-1",
		},
		&Pose{
			FrameKey:   "frame/rover",
			Source:     "tracker/odom",
			Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 4.2}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt: timestamp.New(t2),
		},
	)
	source.PublishEstimates(&PoseEstimate{
		FrameKey:   "frame/rover",
		Source:     "estimate/fused",
		Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.8}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt: timestamp.New(t2),
		Confidence: new(0.85),
		Rule:       "confidence-weighted",
		Inputs: []*PoseEstimateInput{
			{FrameKey: "frame/rover", Source: "tracker/camera", CapturedAt: timestamp.New(t1), CalibrationRev: "cal-1"},
			{FrameKey: "frame/rover", Source: "tracker/odom", CapturedAt: timestamp.New(t2)},
		},
	})

	// Follow the source into Live and wait until both observations and the estimate arrive.
	live := NewLive()
	applied := make(chan []*Pose, 2)
	done := make(chan error, 1)
	go func() {
		done <- live.Follow(t.Context(), source, func(p []*Pose) { applied <- p })
	}()
	batch := <-applied
	if len(batch) != 2 {
		t.Fatalf("applied %d observations, want 2", len(batch))
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("follow: %v", err)
	}

	// Verify both raw observations and the separate linked estimate remain intact.
	obs := live.Observations("frame/rover")
	if len(obs) != 2 {
		t.Fatalf("got %d observations, want 2", len(obs))
	}
	if obs[0].GetSource() != "tracker/camera" || obs[0].GetTransform().GetPosition().GetX() != 3.6 || obs[0].Confidence == nil || *obs[0].Confidence != 0.90 || obs[0].GetCalibrationRev() != "cal-1" {
		t.Fatalf("unexpected camera observation: %+v", obs[0])
	}
	if obs[1].GetSource() != "tracker/odom" || obs[1].GetTransform().GetPosition().GetX() != 4.2 || obs[1].Confidence != nil || obs[1].GetCalibrationRev() != "" {
		t.Fatalf("unexpected odom observation: %+v", obs[1])
	}
	ests := live.Estimates("frame/rover")
	if len(ests) != 1 || ests[0].GetSource() != "estimate/fused" || len(ests[0].GetInputs()) != 2 {
		t.Fatalf("unexpected estimates: %+v", ests)
	}
}

// TestCompareAtAndFormatComparison checks pinned-time comparison of two
// sources (one calibrated with confidence, one uncalibrated without
// confidence) plus a separate linked estimate and verifies distance apart,
// ages, missing-calibration flags and canonical text readout.
func TestCompareAtAndFormatComparison(t *testing.T) {
	// Prepare two observations at different times/positions and one fused estimate.
	tCam := time.UnixMilli(1000).UTC()
	tOdom := time.UnixMilli(1200).UTC()
	pinned := time.UnixMilli(1500).UTC()
	observations := []*Pose{
		{
			FrameKey:       "frame/rover",
			Source:         "tracker/camera",
			Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.6, Y: 0, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt:     timestamp.New(tCam),
			Confidence:     new(0.90),
			CalibrationRev: "cal-1",
		},
		{
			FrameKey:   "frame/rover",
			Source:     "tracker/odom",
			Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 4.2, Y: 0.8, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt: timestamp.New(tOdom),
		},
	}
	estimates := []*PoseEstimate{
		{
			FrameKey:     "frame/rover",
			Source:       "estimate/fused",
			Transform:    &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.8, Y: 0.2, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt:   timestamp.New(tOdom),
			Confidence:   new(0.85),
			Rule:         "confidence-weighted",
			FlowgraphKey: "flowgraph/lab",
			NodeId:       "fuse-1",
			Inputs: []*PoseEstimateInput{
				{FrameKey: "frame/rover", Source: "tracker/camera", CapturedAt: timestamp.New(tCam), CalibrationRev: "cal-1"},
				{FrameKey: "frame/rover", Source: "tracker/odom", CapturedAt: timestamp.New(tOdom)},
			},
		},
	}

	// Evaluate the comparison at pinned time.
	cmp := CompareAt("frame/rover", pinned, observations, estimates, time.Second)
	if !cmp.GetMissingCalibration() {
		t.Fatalf("expected missing_calibration=true")
	}
	if len(cmp.GetObservations()) != 2 {
		t.Fatalf("got %d observations, want 2", len(cmp.GetObservations()))
	}
	if cmp.GetObservations()[0].GetAgeMs() != 500 || cmp.GetObservations()[1].GetAgeMs() != 300 {
		t.Fatalf("ages = (%d, %d), want (500, 300)", cmp.GetObservations()[0].GetAgeMs(), cmp.GetObservations()[1].GetAgeMs())
	}
	if cmp.GetObservations()[0].GetMissingCalibration() || !cmp.GetObservations()[1].GetMissingCalibration() {
		t.Fatalf("missing calibration flags = (%v, %v), want (false, true)", cmp.GetObservations()[0].GetMissingCalibration(), cmp.GetObservations()[1].GetMissingCalibration())
	}

	// Check Euclidean distance apart (sqrt(0.6^2 + 0.8^2) = 1.0 m) and missing calibration propagation.
	if len(cmp.GetDisagreements()) != 1 {
		t.Fatalf("got %d disagreements, want 1", len(cmp.GetDisagreements()))
	}
	d := cmp.GetDisagreements()[0]
	if math.Abs(d.GetDistanceMeters()-1.0) > 1e-9 {
		t.Fatalf("distance = %v, want 1.0", d.GetDistanceMeters())
	}
	if !d.GetMissingCalibration() || len(d.GetMissingCalibrationSources()) != 1 || d.GetMissingCalibrationSources()[0] != "tracker/odom" {
		t.Fatalf("unexpected disagreement missing calibration: %+v", d)
	}
	if len(cmp.GetEstimates()) != 1 || !cmp.GetEstimates()[0].GetMissingCalibration() {
		t.Fatalf("expected estimate missing calibration flag: %+v", cmp.GetEstimates())
	}

	// Verify the canonical text readout includes both positions, ages, sources,
	// distance apart, missing calibration warning and separate estimate.
	text := FormatComparison(cmp)
	for _, want := range []string{
		"Frame: frame/rover",
		"Warning: missing calibration on tracker/odom",
		"tracker/camera: pos (3.600, 0.000, 0.000) m | age 500 ms | confidence 0.90 | calibration cal-1 | observed",
		"tracker/odom: pos (4.200, 0.800, 0.000) m | age 300 ms | confidence none | calibration missing | observed",
		"tracker/camera <-> tracker/odom: 1.000 m (uncalibrated: tracker/odom)",
		"estimate/fused [confidence-weighted]: pos (3.800, 0.200, 0.000) m | age 300 ms | confidence 0.85 | inputs: tracker/camera, tracker/odom | missing input calibration | observed",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text readout missing %q:\n%s", want, text)
		}
	}
}
