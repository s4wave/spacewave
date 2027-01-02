package s4wave_timeline

import (
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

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

// TestEvaluateRecordingAtGapAndOfflineEditConflictRecovery verifies scrubbing
// across missing samples never fabricates interpolated observations and that
// offline PutTrack edits recover cleanly or surface revision conflicts safely.
func TestEvaluateRecordingAtGapAndOfflineEditConflictRecovery(t *testing.T) {
	// Build a control track with an aligned recording containing explicit and distance gaps.
	const sec = int64(time.Second)
	track := &Track{
		Id:   "trk/dim",
		Name: "Dimmer",
		Kind: TrackKind_TRACK_KIND_CONTROL,
		Clips: []*Clip{{
			Id:         "clip/1",
			Name:       "Fade",
			StartNs:    0,
			DurationNs: uint64(4 * sec),
			Body: &Clip_Control{Control: &ControlClip{
				Channel: "dimmer",
				Keyframes: []*ControlKeyframe{
					{OffsetNs: 0, Value: 0, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
					{OffsetNs: uint64(4 * sec), Value: 1, Interpolation: CurveInterpolation_CURVE_INTERPOLATION_LINEAR},
				},
			}},
		}},
		RecordingRef: &TrackRecordingRef{
			SourceKey:     "rec/stage",
			Label:         "Stage capture",
			Channel:       "dimmer",
			ClockOffsetNs: 500_000_000,
			MaxGapNs:      sec,
			Samples: []*RecordingSample{
				{OffsetNs: 0, Value: 0.15, Present: true},
				{OffsetNs: 500_000_000, Value: 0.60, Present: true},
				{OffsetNs: sec, Value: 0, Present: false},
				{OffsetNs: 1_500_000_000, Value: 0.50, Present: true},
				{OffsetNs: 3_000_000_000, Value: 0.90, Present: true},
			},
		},
	}

	// Exact hit at 1.0 s returns the real sample; midpoint 0.75 s returns preceding real sample without interpolating.
	exact := EvaluateRecordingAt(track, sec)
	if exact == nil || exact.InGap || !exact.HasRecorded || !exact.ExactMatch || exact.Recorded != 0.60 {
		t.Fatalf("exact sample mismatch: %+v", exact)
	}
	between := EvaluateRecordingAt(track, 750_000_000)
	if between == nil || between.InGap || !between.HasRecorded || between.ExactMatch || between.SampleOffsetNs != 500_000_000 || between.Recorded != 0.15 {
		t.Fatalf("between sample must return real preceding observation without interpolating: %+v", between)
	}

	// Explicit missing sample at 1.5 s and distance gap at 2.75 s both report InGap with zero fabricated recorded value.
	explicitGap := EvaluateRecordingAt(track, 1_500_000_000)
	if explicitGap == nil || !explicitGap.InGap || explicitGap.HasRecorded || !explicitGap.HasLastObserved || explicitGap.LastObservedOffsetNs != sec || explicitGap.LastRecorded != 0.60 {
		t.Fatalf("explicit gap mismatch: %+v", explicitGap)
	}
	distanceGap := EvaluateRecordingAt(track, 2_750_000_000)
	if distanceGap == nil || !distanceGap.InGap || distanceGap.HasRecorded || !distanceGap.HasLastObserved || distanceGap.LastObservedOffsetNs != 2*sec || distanceGap.LastRecorded != 0.50 {
		t.Fatalf("distance gap mismatch: %+v", distanceGap)
	}

	// Exercise offline edit recovery and concurrent revision conflict in a real World.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController("test-timeline-offline", tb.EngineID, world.NewSchema(TimelineTypes).LookupOp)
	if _, err := tb.Bus.AddController(ctx, opc, nil); err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(tb.Engine, true)
	now := timestamppb.Now()
	if _, _, err := ws.ApplyWorldOp(ctx, &CreateTimelineOp{
		ObjectKey: "timeline/offline",
		Name:      "Offline Test",
		Timebase:  &SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: now,
	}, ""); err != nil {
		t.Fatalf("create timeline: %v", err)
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey: "timeline/offline",
		Track:     track,
		Timestamp: now,
	}, ""); err != nil {
		t.Fatalf("initial put track: %v", err)
	}
	baseRev, found, err := world.GetObjectRev(ctx, ws, "timeline/offline")
	if err != nil || !found {
		t.Fatalf("get rev: %v %v", found, err)
	}

	// Editor A reconnects cleanly when no concurrent edit occurred (rev matches baseRev).
	editA1 := track.CloneVT()
	editA1.Name = "Dimmer A1"
	if _, _, err := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        "timeline/offline",
		Track:            editA1,
		ExpectedRevision: baseRev,
		Timestamp:        now,
	}, ""); err != nil {
		t.Fatalf("clean reconnect edit failed: %v", err)
	}
	midRev, _, err := world.GetObjectRev(ctx, ws, "timeline/offline")
	if err != nil {
		t.Fatalf("get mid rev: %v", err)
	}

	// Editor B commits while Editor A is offline from midRev; Editor A's reconnect write is refused safely.
	editB := editA1.CloneVT()
	editB.Name = "Dimmer B"
	if _, _, err := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        "timeline/offline",
		Track:            editB,
		ExpectedRevision: midRev,
		Timestamp:        now,
	}, ""); err != nil {
		t.Fatalf("editor B edit failed: %v", err)
	}
	editA2 := editA1.CloneVT()
	editA2.Name = "Dimmer A2"
	if _, _, err := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        "timeline/offline",
		Track:            editA2,
		ExpectedRevision: midRev,
		Timestamp:        now,
	}, ""); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("expected ErrStaleRevision on conflicting reconnect, got %v", err)
	}
	latest, err := ReadTimeline(ctx, ws, "timeline/offline")
	if err != nil || latest.GetTracks()[0].GetName() != "Dimmer B" {
		t.Fatalf("expected Editor B preserved without silent overwrite, got %+v err=%v", latest, err)
	}

	// After reading latestRev, Editor A resolves explicitly at latestRev and commits cleanly.
	latestRev, _, err := world.GetObjectRev(ctx, ws, "timeline/offline")
	if err != nil {
		t.Fatalf("get latest rev: %v", err)
	}
	if _, _, err := ws.ApplyWorldOp(ctx, &PutTrackOp{
		ObjectKey:        "timeline/offline",
		Track:            editA2,
		ExpectedRevision: latestRev,
		Timestamp:        now,
	}, ""); err != nil {
		t.Fatalf("resolved conflict edit failed: %v", err)
	}
	finalTL, err := ReadTimeline(ctx, ws, "timeline/offline")
	if err != nil || finalTL.GetTracks()[0].GetName() != "Dimmer A2" {
		t.Fatalf("expected resolved edit A2, got %+v err=%v", finalTL, err)
	}
}

// BenchmarkCompareTrackRecording compares a recording with an authored curve of
// n keyframes and n samples. Its time grows with n, not with its square.
func BenchmarkCompareTrackRecording(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			// Author one keyframe and one sample per millisecond.
			keyframes := make([]*ControlKeyframe, n)
			samples := make([]*RecordingSample, n)
			for i := range n {
				keyframes[i] = &ControlKeyframe{OffsetNs: uint64(i) * 1e6, Value: float64(i % 2)}
				samples[i] = &RecordingSample{OffsetNs: int64(i) * 1e6, Value: 0.5, Present: true}
			}
			track := &Track{
				Id:   "ctl",
				Kind: TrackKind_TRACK_KIND_CONTROL,
				Clips: []*Clip{{
					Id:         "c1",
					DurationNs: uint64(n) * 1e6,
					Body:       &Clip_Control{Control: &ControlClip{Channel: "dimmer", Keyframes: keyframes}},
				}},
				RecordingRef: &TrackRecordingRef{SourceKey: "recording", Channel: "dimmer", Samples: samples},
			}

			// Compare the whole recording in each iteration.
			for b.Loop() {
				if comp := CompareTrackRecording(track); !comp.HasMaxDiff {
					b.Fatal("the comparison found no difference")
				}
			}
		})
	}
}
