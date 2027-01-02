package s4wave_timeline

import (
	"math"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	"gotest.tools/v3/assert"
)

// TestTimelineProtoRoundtrip verifies binary and JSON roundtrip fidelity for a
// full Timeline including SMPTE timebase, WAIT_OPERATOR segments, all four
// typed tracks, 3D motion curves, SafetyBounds, and BeatMarkers.
func TestTimelineProtoRoundtrip(t *testing.T) {
	// Build a Timeline exercising every top-level domain structure.
	now := timestamppb.Now()
	original := &Timeline{
		Name: "Main Stage Show",
		Timebase: &SmpteTimebase{
			FpsNum:    30000,
			FpsDen:    1001,
			DropFrame: true,
			EpochNs:   0,
		},
		Segments: []*Segment{
			{
				Id:         "seg-intro",
				Name:       "Intro",
				StartNs:    0,
				DurationNs: 10_000_000_000,
				GateMode:   SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
			},
			{
				Id:         "seg-act1",
				Name:       "Act 1 Launch",
				StartNs:    10_000_000_000,
				DurationNs: 30_000_000_000,
				GateMode:   SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
				GateLabel:  "Confirm stage clear before Act 1",
			},
		},
		Tracks: []*Track{
			{
				Id:       "trk-audio",
				Name:     "FOH Stereo",
				Kind:     TrackKind_TRACK_KIND_AUDIO,
				PortName: "audio",
				Clips: []*Clip{{
					Id:         "clip-intro-bed",
					Name:       "Intro Bed",
					StartNs:    0,
					DurationNs: 10_000_000_000,
					Body: &Clip_Audio{Audio: &AudioClip{
						ObjectKey:    "unixfs/show-assets",
						Path:         "/audio/intro.wav",
						GainDb:       -3.5,
						SampleRateHz: 48000,
						Channels:     2,
					}},
				}},
			},
			{
				Id:       "trk-control",
				Name:     "House Dimmer",
				Kind:     TrackKind_TRACK_KIND_CONTROL,
				PortName: "control",
				Clips: []*Clip{{
					Id:         "clip-dimmer-fade",
					Name:       "Fade Down",
					StartNs:    0,
					DurationNs: 5_000_000_000,
					Body: &Clip_Control{Control: &ControlClip{
						Channel: "dmx/1/dimmer",
						Keyframes: []*ControlKeyframe{
							{OffsetNs: 0, Value: 1.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
							{OffsetNs: 5_000_000_000, Value: 0.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_STEP},
						},
					}},
				}},
			},
			{
				Id:       "trk-signal",
				Name:     "Pyro Cues",
				Kind:     TrackKind_TRACK_KIND_SIGNAL,
				PortName: "signal",
				Clips: []*Clip{{
					Id:         "clip-cue-1",
					Name:       "Cue Alpha",
					StartNs:    10_000_000_000,
					DurationNs: 1_000_000,
					Body: &Clip_Signal{Signal: &SignalClip{
						CueId:   "cue/alpha",
						Payload: []byte("arm-alpha"),
					}},
				}},
			},
			{
				Id:              "trk-spatial",
				Name:            "Drone 01 Path",
				Kind:            TrackKind_TRACK_KIND_SPATIAL,
				TargetObjectKey: "frame/drone-01",
				PortName:        "spatial",
				Clips: []*Clip{{
					Id:         "clip-orbit",
					Name:       "Stage Orbit",
					StartNs:    10_000_000_000,
					DurationNs: 20_000_000_000,
					Body: &Clip_Spatial{Spatial: &SpatialClip{
						FrameKey: "frame/drone-01",
						Curve: &MotionCurve3D{
							Keyframes: []*MotionKeyframe3D{
								{
									OffsetNs:      0,
									Transform:     &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 0, Y: 2, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
									Interpolation: CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER,
									TangentOut:    &s4wave_scene.Vec3{X: 1, Y: 0.5, Z: 0},
								},
								{
									OffsetNs:      20_000_000_000,
									Transform:     &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 5, Y: 3, Z: -2}, Orientation: &s4wave_scene.Quat{Y: math.Sqrt2 / 2, W: math.Sqrt2 / 2}, Scale: 1},
									Interpolation: CurveInterpolation_CURVE_INTERPOLATION_SLERP,
									TangentIn:     &s4wave_scene.Vec3{X: -1, Y: 0, Z: 0.5},
								},
							},
						},
					}},
				}},
			},
		},
		SafetyBounds: &SafetyBounds{
			MinPosition:          &s4wave_scene.Vec3{X: -10, Y: 0.5, Z: -10},
			MaxPosition:          &s4wave_scene.Vec3{X: 10, Y: 8, Z: 10},
			MaxLinearSpeedMps:    2.5,
			MaxAngularSpeedRadps: 1.5,
			MaxLinearAccelMps2:   4.0,
			HeartbeatTimeoutMs:   250,
		},
		BeatMarkers: []*BeatMarker{
			{TimeNs: 0, Bar: 1, Beat: 1, Bpm: 120.0, Label: "Intro"},
			{TimeNs: 2_000_000_000, Bar: 2, Beat: 1, Bpm: 120.0},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	assert.NilError(t, original.Validate())

	// Roundtrip through protobuf binary encoding.
	raw, err := original.MarshalVT()
	assert.NilError(t, err)
	decoded := &Timeline{}
	assert.NilError(t, decoded.UnmarshalVT(raw))
	assert.Assert(t, original.EqualVT(decoded))

	// Roundtrip through protobuf JSON encoding.
	jsonBytes, err := original.MarshalJSON()
	assert.NilError(t, err)
	jsonDecoded := &Timeline{}
	assert.NilError(t, jsonDecoded.UnmarshalJSON(jsonBytes))
	assert.Assert(t, original.EqualVT(jsonDecoded))
}

// TestSmpteTimebaseFormatting checks SMPTE validation and timecode formatting
// for both non-drop-frame and 29.97 drop-frame timebases.
func TestSmpteTimebaseFormatting(t *testing.T) {
	// Verify standard 30fps non-drop-frame timecode formatting.
	ndf := &SmpteTimebase{FpsNum: 30, FpsDen: 1}
	assert.NilError(t, ndf.Validate())
	assert.Equal(t, ndf.FormatTimecode(0), "00:00:00:00")
	assert.Equal(t, ndf.FormatTimecode(61_500_000_000), "00:01:01:15")

	// Verify 29.97 drop-frame skips frames 00 and 01 at the 1-minute mark.
	df := &SmpteTimebase{FpsNum: 30000, FpsDen: 1001, DropFrame: true}
	assert.NilError(t, df.Validate())
	assert.Equal(t, df.FormatTimecode(0), "00:00:00;00")
	assert.Equal(t, df.FormatTimecode(60_000_000_000), "00:01:00;02")

	// Reject drop-frame on an incompatible frame rate.
	badDF := &SmpteTimebase{FpsNum: 24, FpsDen: 1, DropFrame: true}
	assert.Assert(t, badDF.Validate() != nil)
}

// TestTimelineValidationRejectsInvalid checks domain invariants for clips,
// curves, safety bounds, and beat markers.
func TestTimelineValidationRejectsInvalid(t *testing.T) {
	// Reject a clip whose body does not match its enclosing track kind.
	badTrack := &Track{
		Id:   "trk-1",
		Kind: TrackKind_TRACK_KIND_AUDIO,
		Clips: []*Clip{{
			Id:   "c1",
			Body: &Clip_Signal{Signal: &SignalClip{CueId: "cue/x"}},
		}},
	}
	assert.Assert(t, badTrack.Validate() != nil)

	// Reject out-of-order keyframes in a 3D motion curve.
	badCurve := &MotionCurve3D{
		Keyframes: []*MotionKeyframe3D{
			{OffsetNs: 200, Transform: s4wave_scene.IdentityTransform()},
			{OffsetNs: 100, Transform: s4wave_scene.IdentityTransform()},
		},
	}
	assert.Assert(t, badCurve.Validate() != nil)

	// Reject inverted safety bounds and negative kinematic limits.
	badBounds := &SafetyBounds{
		MinPosition: &s4wave_scene.Vec3{X: 5, Y: 0, Z: 0},
		MaxPosition: &s4wave_scene.Vec3{X: 1, Y: 2, Z: 2},
	}
	assert.Assert(t, badBounds.Validate() != nil)
	negSpeed := &SafetyBounds{MaxLinearSpeedMps: -1}
	assert.Assert(t, negSpeed.Validate() != nil)

	// Verify ContainsPosition checks AABB membership.
	goodBounds := &SafetyBounds{
		MinPosition: &s4wave_scene.Vec3{X: -1, Y: 0, Z: -1},
		MaxPosition: &s4wave_scene.Vec3{X: 1, Y: 2, Z: 1},
	}
	assert.Assert(t, goodBounds.ContainsPosition(&s4wave_scene.Vec3{X: 0, Y: 1, Z: 0}))
	assert.Assert(t, !goodBounds.ContainsPosition(&s4wave_scene.Vec3{X: 2, Y: 1, Z: 0}))

	// Enforce a box with a corner at the origin, which encodes to no bytes.
	originBounds := &SafetyBounds{
		MinPosition: &s4wave_scene.Vec3{},
		MaxPosition: &s4wave_scene.Vec3{X: 1, Y: 2, Z: 1},
	}
	assert.NilError(t, originBounds.Validate())
	assert.Assert(t, !originBounds.ContainsPosition(&s4wave_scene.Vec3{X: -5, Y: 1, Z: 0}))
	originBounds.MaxPosition = &s4wave_scene.Vec3{X: -1, Y: -2, Z: -1}
	assert.Assert(t, originBounds.Validate() != nil)

	// Reject a clip and a segment whose end passes the signed nanosecond clock.
	for _, start := range []uint64{math.MaxInt64, math.MaxUint64} {
		clip := &Clip{Id: "c1", StartNs: start, DurationNs: 2, Body: &Clip_Signal{Signal: &SignalClip{CueId: "cue/x"}}}
		assert.ErrorContains(t, clip.ValidateForTrackKind(TrackKind_TRACK_KIND_SIGNAL), "timeline clock")
		seg := &Segment{Id: "s1", Name: "s1", StartNs: start, DurationNs: 2, GateMode: SegmentGateMode_SEGMENT_GATE_MODE_AUTO}
		assert.ErrorContains(t, seg.Validate(), "timeline clock")
	}

	// Reject beat markers with zero bar or non-positive BPM.
	assert.Assert(t, (&BeatMarker{Bar: 0, Beat: 1, Bpm: 120}).Validate() != nil)
	assert.Assert(t, (&BeatMarker{Bar: 1, Beat: 1, Bpm: 0}).Validate() != nil)
}

// TestTimelineWorldOps exercises all atomic Timeline World operations through
// a real World testbed and verifies both mutations and error refusals.
func TestTimelineWorldOps(t *testing.T) {
	// Start an in-memory World testbed with Timeline operations registered.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	assert.NilError(t, err)
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-timeline-ops", tb.EngineID, world.NewSchema(TimelineTypes).LookupOp)
	_, err = tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)

	// Create a Timeline object and confirm its type and initial state.
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	const key = "timeline/show-1"
	_, _, err = ws.ApplyWorldOp(ctx, &CreateTimelineOp{
		ObjectKey: key,
		Name:      "Show 1",
		Timebase:  &SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	typ, err := world_types.GetObjectType(ctx, ws, key)
	assert.NilError(t, err)
	assert.Equal(t, typ, TimelineTypeID)

	// Put two segments (one AUTO, one WAIT_OPERATOR) and replace one in place.
	_, _, err = ws.ApplyWorldOp(ctx, &PutSegmentOp{
		ObjectKey: key,
		Segment: &Segment{
			Id:         "seg-1",
			Name:       "Warmup",
			StartNs:    0,
			DurationNs: 5_000_000_000,
			GateMode:   SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &PutSegmentOp{
		ObjectKey: key,
		Segment: &Segment{
			Id:         "seg-2",
			Name:       "Main Cue",
			StartNs:    5_000_000_000,
			DurationNs: 10_000_000_000,
			GateMode:   SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
			GateLabel:  "Hold for GO",
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)

	// Put a spatial track, add a 3D motion clip, and refuse a mismatched clip.
	_, _, err = ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey: key,
		Track: &Track{
			Id:              "trk-spatial",
			Name:            "Rig A",
			Kind:            TrackKind_TRACK_KIND_SPATIAL,
			TargetObjectKey: "frame/rig-a",
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &PutClipOp{
		ObjectKey: key,
		TrackId:   "trk-spatial",
		Clip: &Clip{
			Id:         "clip-move-1",
			Name:       "Lift",
			StartNs:    5_000_000_000,
			DurationNs: 4_000_000_000,
			Body: &Clip_Spatial{Spatial: &SpatialClip{
				FrameKey: "frame/rig-a",
				Curve: &MotionCurve3D{
					Keyframes: []*MotionKeyframe3D{
						{OffsetNs: 0, Transform: s4wave_scene.IdentityTransform()},
					},
				},
			}},
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, mismatchErr := ws.ApplyWorldOp(ctx, &PutClipOp{
		ObjectKey: key,
		TrackId:   "trk-spatial",
		Clip: &Clip{
			Id:   "clip-bad",
			Body: &Clip_Signal{Signal: &SignalClip{CueId: "wrong-kind"}},
		},
		Timestamp: now,
	}, "")
	assert.Assert(t, mismatchErr != nil)

	// Update safety bounds and beat markers atomically.
	_, _, err = ws.ApplyWorldOp(ctx, &SetSafetyBoundsOp{
		ObjectKey: key,
		SafetyBounds: &SafetyBounds{
			MinPosition:        &s4wave_scene.Vec3{X: -5, Y: 0, Z: -5},
			MaxPosition:        &s4wave_scene.Vec3{X: 5, Y: 5, Z: 5},
			MaxLinearSpeedMps:  2.0,
			HeartbeatTimeoutMs: 500,
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &PutBeatMarkersOp{
		ObjectKey: key,
		BeatMarkers: []*BeatMarker{
			{TimeNs: 0, Bar: 1, Beat: 1, Bpm: 128.0, Label: "Downbeat"},
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)

	// Read back the Timeline and verify all mutations landed atomically.
	tl, err := ReadTimeline(ctx, ws, key)
	assert.NilError(t, err)
	assert.Equal(t, len(tl.GetSegments()), 2)
	assert.Equal(t, tl.GetSegments()[1].GetGateMode(), SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR)
	assert.Equal(t, len(tl.GetTracks()), 1)
	assert.Equal(t, len(tl.GetTracks()[0].GetClips()), 1)
	assert.Equal(t, tl.GetSafetyBounds().GetHeartbeatTimeoutMs(), uint64(500))
	assert.Equal(t, len(tl.GetBeatMarkers()), 1)

	// Delete the clip, segment, and track, and verify missing deletes are refused.
	_, _, err = ws.ApplyWorldOp(ctx, &DeleteClipOp{ObjectKey: key, TrackId: "trk-spatial", ClipId: "clip-move-1", Timestamp: now}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &DeleteClipOp{ObjectKey: key, TrackId: "trk-spatial", ClipId: "clip-move-1", Timestamp: now}, "")
	assert.Assert(t, err != nil)
	_, _, err = ws.ApplyWorldOp(ctx, &DeleteSegmentOp{ObjectKey: key, SegmentId: "seg-1", Timestamp: now}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &DeleteTrackOp{ObjectKey: key, TrackId: "trk-spatial", Timestamp: now}, "")
	assert.NilError(t, err)

	// Verify final state after deletions.
	tl, err = ReadTimeline(ctx, ws, key)
	assert.NilError(t, err)
	assert.Equal(t, len(tl.GetSegments()), 1)
	assert.Equal(t, len(tl.GetTracks()), 0)
}
