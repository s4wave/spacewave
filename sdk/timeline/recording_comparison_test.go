package s4wave_timeline

import (
	"errors"
	"math"
	"testing"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"gotest.tools/v3/assert"
)

// TestPutTrackOpStaleRevisionRefused verifies that PutTrackOp refuses edits
// targeting an outdated object revision while leaving the newer track intact,
// and allows an undo edit once the caller supplies the current revision.
func TestPutTrackOpStaleRevisionRefused(t *testing.T) {
	// Start an in-memory World testbed with Timeline operations registered.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	assert.NilError(t, err)
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-timeline-rev", tb.EngineID, world.NewSchema(TimelineTypes).LookupOp)
	_, err = tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)

	// Create a Timeline object and seed an initial control track.
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	const key = "timeline/rev-test"
	_, _, err = ws.ApplyWorldOp(ctx, &CreateTimelineOp{
		ObjectKey: key,
		Name:      "Rev Test",
		Timebase:  &SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	initialTrack := &Track{
		Id:   "trk-dim",
		Name: "Dimmer v1",
		Kind: TrackKind_TRACK_KIND_CONTROL,
		Clips: []*Clip{{
			Id:         "clip-1",
			Name:       "Fade",
			StartNs:    0,
			DurationNs: 4_000_000_000,
			Body: &Clip_Control{Control: &ControlClip{
				Channel: "dimmer",
				Keyframes: []*ControlKeyframe{
					{OffsetNs: 0, Value: 0.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
					{OffsetNs: 4_000_000_000, Value: 1.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
				},
			}},
		}},
	}
	_, _, err = ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey: key,
		Track:     initialTrack,
		Timestamp: now,
	}, "")
	assert.NilError(t, err)

	// Record the object revision after the initial track write.
	rev1, found, err := world.GetObjectRev(ctx, ws, key)
	assert.NilError(t, err)
	assert.Assert(t, found)
	assert.Assert(t, rev1 > 0)

	// Apply an update with the matching expected revision and confirm rev advances.
	updatedTrack := initialTrack.CloneVT()
	updatedTrack.Name = "Dimmer v2"
	_, _, err = ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        key,
		Track:            updatedTrack,
		Timestamp:        now,
		ExpectedRevision: rev1,
	}, "")
	assert.NilError(t, err)
	rev2, found, err := world.GetObjectRev(ctx, ws, key)
	assert.NilError(t, err)
	assert.Assert(t, found)
	assert.Assert(t, rev2 > rev1, "expected revision to advance from %d, got %d", rev1, rev2)

	// Refuse a second edit composed against the stale previous revision.
	staleTrack := initialTrack.CloneVT()
	staleTrack.Name = "Dimmer stale overwrite"
	_, _, staleErr := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        key,
		Track:            staleTrack,
		Timestamp:        now,
		ExpectedRevision: rev1,
	}, "")
	assert.Assert(t, staleErr != nil)
	assert.Assert(t, errors.Is(staleErr, ErrStaleRevision), "expected ErrStaleRevision, got %v", staleErr)
	assert.Assert(t, world.IsOpRefusedError(staleErr), "expected OpRefusedError, got %v", staleErr)

	// Confirm the newer track remained intact after the refused stale edit.
	tl, err := ReadTimeline(ctx, ws, key)
	assert.NilError(t, err)
	assert.Equal(t, len(tl.GetTracks()), 1)
	assert.Equal(t, tl.GetTracks()[0].GetName(), "Dimmer v2")

	// Apply an undo edit using the current revision and verify restoration.
	_, _, err = ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        key,
		Track:            initialTrack,
		Timestamp:        now,
		ExpectedRevision: rev2,
	}, "")
	assert.NilError(t, err)
	tl, err = ReadTimeline(ctx, ws, key)
	assert.NilError(t, err)
	assert.Equal(t, tl.GetTracks()[0].GetName(), "Dimmer v1")
}

// TestCompareTrackRecordingClockGapsAndMaxDiff verifies clock offset alignment,
// explicit present=false and max_gap_ns gap splitting without interpolation,
// max diff tracking, validation errors, and World round-trip persistence.
func TestCompareTrackRecordingClockGapsAndMaxDiff(t *testing.T) {
	// Build a linear control track ramping from 0.0 to 1.0 over 4 seconds.
	const sec = int64(1_000_000_000)
	track := &Track{
		Id:   "trk-dim",
		Name: "Dimmer",
		Kind: TrackKind_TRACK_KIND_CONTROL,
		Clips: []*Clip{{
			Id:         "clip-ramp",
			Name:       "Ramp",
			StartNs:    0,
			DurationNs: uint64(4 * sec),
			Body: &Clip_Control{Control: &ControlClip{
				Channel: "dimmer",
				Keyframes: []*ControlKeyframe{
					{OffsetNs: 0, Value: 0.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
					{OffsetNs: uint64(4 * sec), Value: 1.0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
				},
			}},
		}},
		RecordingRef: &TrackRecordingRef{
			SourceKey:     "recording/stage-1",
			Label:         "Stage capture",
			Channel:       "dimmer",
			ClockOffsetNs: 500_000_000,
			MaxGapNs:      sec,
			Samples: []*RecordingSample{
				// Aligned to 0.5 s (sim 0.125, diff 0.025) and 1.0 s (sim 0.25, diff 0.20).
				{OffsetNs: 0, Value: 0.15, Present: true},
				{OffsetNs: 500_000_000, Value: 0.45, Present: true},
				// Explicit missing-data gap splits segment 1 and segment 2.
				{OffsetNs: sec, Value: 0, Present: false},
				// Aligned to 2.0 s (sim 0.50, diff 0.00).
				{OffsetNs: 1_500_000_000, Value: 0.50, Present: true},
				// Distance gap (1.5 s > max_gap_ns 1.0 s) splits segment 2 and segment 3.
				// Aligned to 3.5 s (sim 0.875, diff 0.025).
				{OffsetNs: 3_000_000_000, Value: 0.90, Present: true},
			},
		},
	}
	assert.NilError(t, track.Validate())

	// Compare the aligned recording against the simulated curve.
	comp := CompareTrackRecording(track)
	assert.Assert(t, comp != nil)
	assert.Equal(t, comp.SourceKey, "recording/stage-1")
	assert.Equal(t, comp.GapCount, 2)
	assert.Equal(t, len(comp.Segments), 3)
	assert.Equal(t, len(comp.Segments[0].Points), 2)
	assert.Equal(t, len(comp.Segments[1].Points), 1)
	assert.Equal(t, len(comp.Segments[2].Points), 1)
	assert.Equal(t, comp.Segments[0].Points[0].OffsetNs, int64(500_000_000))
	assert.Equal(t, comp.Segments[2].Points[0].OffsetNs, int64(3_500_000_000))

	// Verify the maximum difference and its exact aligned coordinates.
	assert.Assert(t, comp.HasMaxDiff)
	assert.Equal(t, comp.MaxDiffOffsetNs, sec)
	assert.Assert(t, math.Abs(comp.MaxDiff-0.20) < 1e-9, "got max diff %v", comp.MaxDiff)
	assert.Assert(t, math.Abs(comp.MaxDiffRecorded-0.45) < 1e-9, "got recorded %v", comp.MaxDiffRecorded)
	assert.Assert(t, math.Abs(comp.MaxDiffSimulated-0.25) < 1e-9, "got simulated %v", comp.MaxDiffSimulated)

	// Return nil for a track without a recording reference.
	noRec := track.CloneVT()
	noRec.RecordingRef = nil
	assert.Assert(t, CompareTrackRecording(noRec) == nil)

	// Reject invalid recording references (empty source, negative max gap, out-of-order samples).
	badSource := track.CloneVT()
	badSource.RecordingRef.SourceKey = "   "
	assert.Assert(t, badSource.Validate() != nil)
	badGap := track.CloneVT()
	badGap.RecordingRef.MaxGapNs = -1
	assert.Assert(t, badGap.Validate() != nil)
	badOrder := track.CloneVT()
	badOrder.RecordingRef.Samples = []*RecordingSample{
		{OffsetNs: 200, Value: 0.1, Present: true},
		{OffsetNs: 100, Value: 0.2, Present: true},
	}
	assert.Assert(t, badOrder.Validate() != nil)

	// Verify PutTrackOp persists and reads back RecordingRef in World.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	assert.NilError(t, err)
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-timeline-rec", tb.EngineID, world.NewSchema(TimelineTypes).LookupOp)
	_, err = tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	const key = "timeline/rec-test"
	_, _, err = ws.ApplyWorldOp(ctx, &CreateTimelineOp{
		ObjectKey: key,
		Name:      "Rec Test",
		Timebase:  &SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, err = ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey: key,
		Track:     track,
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	tl, err := ReadTimeline(ctx, ws, key)
	assert.NilError(t, err)
	assert.Assert(t, tl.GetTracks()[0].GetRecordingRef().EqualVT(track.GetRecordingRef()))
}
