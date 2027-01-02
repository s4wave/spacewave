package core_poserecorder

import (
	"bytes"
	"context"
	"math"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	"github.com/s4wave/spacewave/testbed"
)

// TestResumeMarksGap checks that a recorder reopening an object marks a gap
// just after the committed history, so a reader never joins the last pose
// before an outage to the first pose after it, and that a non-finite pose
// records nothing.
func TestResumeMarksGap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// The first writer records two poses and commits them.
	const key = "timeseries/rover"
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(0.001, 0.1)}
	pose := func(ms int64) *posetrack.Pose {
		return &posetrack.Pose{
			FrameKey:   "frame/rover",
			Transform:  s4wave_scene.IdentityTransform(),
			CapturedAt: timestamppb.New(time.UnixMilli(ms)),
		}
	}
	store, rec, err := openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.apply([]*posetrack.Pose{pose(1000)}); err != nil {
		t.Fatal(err)
	}
	// A pose with an Inf component is skipped, not refused, so the
	// subscription survives it and no series takes part of it.
	bad := pose(1050)
	bad.Transform.Position = &s4wave_scene.Vec3{X: math.Inf(1)}
	if err := rec.apply([]*posetrack.Pose{bad}); err != nil {
		t.Fatalf("non-finite pose: %v", err)
	}
	if err := rec.apply([]*posetrack.Pose{pose(1100)}); err != nil {
		t.Fatal(err)
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatal(err)
	}

	// A second writer resumes, records a pose after the outage, and commits.
	store, rec, err = openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.apply([]*posetrack.Pose{pose(900), pose(5000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatal(err)
	}

	// Each component holds the two poses, a stale marker just after them,
	// and the pose after the outage; the late pose at 900 appends nothing.
	want := []struct {
		t     int64
		stale bool
	}{{1000, false}, {1100, false}, {1101, true}, {5000, false}}
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			r := timeseries.NewReader(kv)
			table, err := r.Table(ctx)
			if err != nil {
				return err
			}
			matched := timeseries.MatchSeries(labels.EmptyLabels(), table, nil)
			if len(matched) != len(Components) {
				t.Fatalf("table holds %d series, want %d", len(matched), len(Components))
			}
			series, err := r.Select(ctx, math.MinInt64, math.MaxInt64, matched)
			if err != nil {
				return err
			}
			for _, s := range series {
				it := s.Iterator(nil)
				var i int
				for it.Next() == chunkenc.ValFloat {
					ts, v := it.At()
					if i >= len(want) || ts != want[i].t || value.IsStaleNaN(v) != want[i].stale {
						t.Fatalf("%s sample %d is (%d, stale %v), want %+v", s.Labels(), i, ts, value.IsStaleNaN(v), want)
					}
					i++
				}
				if i != len(want) {
					t.Fatalf("%s holds %d samples, want %d", s.Labels(), i, len(want))
				}
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// corruptLastChunk cuts the last chunk of each series in the object's one
// segment short, so its last sample does not decode.
func corruptLastChunk(t *testing.T, ctx context.Context, eng world.Engine, key string) {
	t.Helper()
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			// Open the object's tree for the change.
			kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, true)
			if err != nil {
				return err
			}
			defer kv.Discard()

			// Read the segment, whose keys start with 0x02.
			var segKey, segValue []byte
			if err := kv.ScanPrefix(ctx, []byte{0x02}, func(key, value []byte) error {
				segKey, segValue = bytes.Clone(key), bytes.Clone(value)
				return nil
			}); err != nil {
				return err
			}
			seg := &timeseries.Segment{}
			if err := seg.UnmarshalVT(segValue); err != nil {
				return err
			}

			// Store it back with each last chunk cut short.
			for _, s := range seg.GetSeries() {
				c := s.GetChunks()[len(s.GetChunks())-1]
				c.Data = c.GetData()[:len(c.GetData())-4]
			}
			data, err := seg.MarshalVT()
			if err != nil {
				return err
			}
			if err := kv.Set(ctx, segKey, data); err != nil {
				return err
			}
			return kv.Commit(ctx)
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestSnapshotReportsCorruptChunk checks that a read of a chunk that does not
// decode fails, rather than returning the samples before the damage as the
// latest pose.
func TestSnapshotReportsCorruptChunk(t *testing.T) {
	// Record poses that move unevenly, so each is its own sample.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const key = "timeseries/corrupt"
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(0.001, 0.1)}
	store, rec, err := openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}
	for i := range int64(20) {
		transform := s4wave_scene.IdentityTransform()
		transform.Position = &s4wave_scene.Vec3{X: float64(i * i), Y: float64(i * i), Z: float64(i * i)}
		if err := rec.apply([]*posetrack.Pose{{
			FrameKey: "frame/rover", Transform: transform, CapturedAt: timestamppb.New(time.UnixMilli(1000 + i*100)),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatal(err)
	}
	corruptLastChunk(t, ctx, tb.Engine, key)

	// The snapshot fails instead of returning an earlier pose.
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			poses, _, err := ReadSnapshotAt(ctx, timeseries.NewReader(kv), "frame/rover", time.UnixMilli(3000))
			if err == nil {
				t.Errorf("read %v from a corrupt chunk", poses)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestMultiSourceAndEstimatePersistAcrossRestart checks Iteration 1 and
// Iteration 2 against a real persisted World timeseries store: two trackers
// report different positions (with confidence vs absence and calibration rev
// vs missing calibration), a separate estimate links both inputs without
// overwriting either tracker, all three survive a restart, and a pinned-time
// comparison returns both positions, ages, sources, distance apart and
// missing-calibration flags.
func TestMultiSourceAndEstimatePersistAcrossRestart(t *testing.T) {
	// Start an isolated World testbed.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Record two competing trackers and one separate linked estimate, then commit.
	const key = "timeseries/rover-multi"
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(0.001, 0.1)}
	store, rec, err := openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}
	tCam := time.UnixMilli(1000).UTC()
	tOdom := time.UnixMilli(1200).UTC()
	camPose := &posetrack.Pose{
		FrameKey:       "frame/rover",
		Source:         "tracker/camera",
		Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.6, Y: 0, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt:     timestamppb.New(tCam),
		Confidence:     new(0.90),
		CalibrationRev: "cal-1",
	}
	odomPose := &posetrack.Pose{
		FrameKey:   "frame/rover",
		Source:     "tracker/odom",
		Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 4.2, Y: 0.8, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt: timestamppb.New(tOdom),
	}
	fusedEst := &posetrack.PoseEstimate{
		FrameKey:     "frame/rover",
		Source:       "estimate/fused",
		Transform:    &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 3.8, Y: 0.2, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt:   timestamppb.New(tOdom),
		Confidence:   new(0.85),
		Rule:         "confidence-weighted",
		FlowgraphKey: "flowgraph/lab",
		NodeId:       "fuse-1",
		Inputs: []*posetrack.PoseEstimateInput{
			{FrameKey: "frame/rover", Source: "tracker/camera", CapturedAt: timestamppb.New(tCam), CalibrationRev: "cal-1"},
			{FrameKey: "frame/rover", Source: "tracker/odom", CapturedAt: timestamppb.New(tOdom)},
		},
	}
	if err := rec.applyUnit([]*posetrack.Pose{camPose, odomPose}, []*posetrack.PoseEstimate{fusedEst}); err != nil {
		t.Fatalf("applyUnit before restart: %v", err)
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatalf("commit before restart: %v", err)
	}

	// Simulate a restart: reopen the timeseries with a brand-new writer, verify
	// the pre-restart comparison, then append post-restart observations for all
	// three streams and commit again.
	pinnedBeforeRestart := time.UnixMilli(1500).UTC()
	var cmp *posetrack.PoseComparison
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			var readErr error
			cmp, readErr = CompareAt(ctx, timeseries.NewReader(kv), "frame/rover", pinnedBeforeRestart)
			return readErr
		})
	})
	if err != nil {
		t.Fatalf("compare after commit: %v", err)
	}
	if len(cmp.GetObservations()) != 2 {
		t.Fatalf("got %d observations, want 2", len(cmp.GetObservations()))
	}
	gotCam := cmp.GetObservations()[0]
	gotOdom := cmp.GetObservations()[1]
	if gotCam.GetSource() != "tracker/camera" || math.Abs(gotCam.GetTransform().GetPosition().GetX()-3.6) > 0.002 || gotCam.GetAgeMs() != 500 || gotCam.Confidence == nil || math.Abs(*gotCam.Confidence-0.90) > 0.002 || gotCam.GetCalibrationRev() != "cal-1" || gotCam.GetMissingCalibration() {
		t.Fatalf("unexpected persisted camera observation: %+v", gotCam)
	}
	if gotOdom.GetSource() != "tracker/odom" || math.Abs(gotOdom.GetTransform().GetPosition().GetX()-4.2) > 0.002 || math.Abs(gotOdom.GetTransform().GetPosition().GetY()-0.8) > 0.002 || gotOdom.GetAgeMs() != 300 || gotOdom.Confidence != nil || gotOdom.GetCalibrationRev() != "" || !gotOdom.GetMissingCalibration() {
		t.Fatalf("unexpected persisted odom observation: %+v", gotOdom)
	}
	if len(cmp.GetDisagreements()) != 1 || math.Abs(cmp.GetDisagreements()[0].GetDistanceMeters()-1.0) > 0.003 || !cmp.GetDisagreements()[0].GetMissingCalibration() {
		t.Fatalf("unexpected persisted disagreement: %+v", cmp.GetDisagreements())
	}
	if len(cmp.GetEstimates()) != 1 {
		t.Fatalf("got %d estimates, want 1", len(cmp.GetEstimates()))
	}
	gotEst := cmp.GetEstimates()[0]
	if gotEst.GetSource() != "estimate/fused" || gotEst.GetRule() != "confidence-weighted" || gotEst.GetFlowgraphKey() != "flowgraph/lab" || gotEst.GetNodeId() != "fuse-1" || len(gotEst.GetInputs()) != 2 || !gotEst.GetMissingCalibration() {
		t.Fatalf("unexpected persisted estimate: %+v", gotEst)
	}

	// Reopen with a new writer (restart), write a post-restart batch, and verify
	// pre-restart observations stay intact and post-restart gap/readings work.
	store, rec, err = openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatalf("reopen after restart: %v", err)
	}
	tPost := time.UnixMilli(5000).UTC()
	postCam := &posetrack.Pose{
		FrameKey:       "frame/rover",
		Source:         "tracker/camera",
		Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 5.0, Y: 0, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt:     timestamppb.New(tPost),
		Confidence:     new(0.0),
		CalibrationRev: "cal-2",
	}
	if err := rec.applyUnit([]*posetrack.Pose{postCam}, nil); err != nil {
		t.Fatalf("applyUnit after restart: %v", err)
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatalf("commit after restart: %v", err)
	}

	// Check that pinned time during the restart outage shows stale last known
	// positions and ages without inventing current locations, and pinned time
	// after restart shows tracker/camera's zero confidence (distinct from absent)
	// and updated calibration rev while tracker/odom retains its last position.
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			reader := timeseries.NewReader(kv)

			// Pre-restart pinned time still sees both original trackers and estimate.
			preCmp, err := CompareAt(ctx, reader, "frame/rover", time.UnixMilli(1200).UTC())
			if err != nil {
				return err
			}
			if len(preCmp.GetObservations()) != 2 || len(preCmp.GetEstimates()) != 1 {
				t.Fatalf("pre-restart snapshot lost records: obs=%d est=%d", len(preCmp.GetObservations()), len(preCmp.GetEstimates()))
			}
			if preCmp.GetObservations()[0].GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
				t.Fatalf("pre-restart camera status = %v, want OBSERVED", preCmp.GetObservations()[0].GetStatus())
			}

			// Outage time shows stale status with the last reliable readings preserved.
			gapCmp, err := CompareAt(ctx, reader, "frame/rover", time.UnixMilli(3000).UTC())
			if err != nil {
				return err
			}
			gapCam := gapCmp.GetObservations()[0]
			if gapCam.GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_STALE || gapCam.GetAgeMs() != 2000 || gapCam.Confidence == nil || math.Abs(*gapCam.Confidence-0.90) > 0.002 {
				t.Fatalf("outage camera observation = %+v, want STALE age 2000 confidence 0.90", gapCam)
			}

			// Post-restart time shows tracker/camera at cal-2 with explicit 0.0 confidence.
			postCmp, err := CompareAt(ctx, reader, "frame/rover", time.UnixMilli(5100).UTC())
			if err != nil {
				return err
			}
			camAfter := postCmp.GetObservations()[0]
			if camAfter.GetCalibrationRev() != "cal-2" || camAfter.Confidence == nil || *camAfter.Confidence != 0.0 || camAfter.GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
				t.Fatalf("post-restart camera observation = %+v, want cal-2 conf=0.0 OBSERVED", camAfter)
			}
			odomAfter := postCmp.GetObservations()[1]
			if odomAfter.GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_STALE || math.Abs(odomAfter.GetTransform().GetPosition().GetX()-4.2) > 0.002 {
				t.Fatalf("post-restart odom observation = %+v, want STALE at x=4.2", odomAfter)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestContinuousFittedStreamRemainsObserved checks that a stationary or linear
// stream compressed by the swinging-door fitter across more than staleAfterMs
// reports age 0 ms and OBSERVED (never falsely STALE) when pinned inside the
// active interpolated span.
func TestContinuousFittedStreamRemainsObserved(t *testing.T) {
	// Start an isolated World testbed and open a pose recorder timeseries.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const key = "timeseries/rover-continuous"
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(0.001, 0.1)}
	store, rec, err := openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}

	// Feed linear motion every 500 ms across 3000 ms so the fitter compresses
	// interior samples between the opening and closing knots.
	for ms := int64(1000); ms <= 4000; ms += 500 {
		x := 1.0 + float64(ms-1000)/1000.0
		pose := &posetrack.Pose{
			FrameKey:       "frame/rover",
			Source:         "tracker/linear",
			Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: x}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			CapturedAt:     timestamppb.New(time.UnixMilli(ms).UTC()),
			Confidence:     new(0.80),
			CalibrationRev: "cal-1",
		}
		if err := rec.applyUnit([]*posetrack.Pose{pose}, nil); err != nil {
			t.Fatalf("apply %d: %v", ms, err)
		}
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Pin at 2500 ms (> 1000 ms after the opening knot at 1000 ms) and verify
	// age is 0 ms, status is OBSERVED, and interpolated x and confidence match.
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			cmp, err := CompareAt(ctx, timeseries.NewReader(kv), "frame/rover", time.UnixMilli(2500).UTC())
			if err != nil {
				return err
			}
			if len(cmp.GetObservations()) != 1 {
				t.Fatalf("got %d observations, want 1", len(cmp.GetObservations()))
			}
			obs := cmp.GetObservations()[0]
			if obs.GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED || obs.GetAgeMs() != 0 {
				t.Fatalf("continuous stream obs = %+v, want OBSERVED age 0", obs)
			}
			if math.Abs(obs.GetTransform().GetPosition().GetX()-2.5) > 0.002 {
				t.Fatalf("interpolated x = %v, want 2.5", obs.GetTransform().GetPosition().GetX())
			}
			if obs.Confidence == nil || math.Abs(*obs.Confidence-0.80) > 0.002 {
				t.Fatalf("confidence = %v, want 0.80", obs.Confidence)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestCompareAtInReferencePersistedTwoScenesSignalLoss verifies persisted
// multi-source observations and estimates evaluate cleanly across two reference
// frames after signal loss without mutating World state on read-only open.
func TestCompareAtInReferencePersistedTwoScenesSignalLoss(t *testing.T) {
	// Start an isolated World testbed and record two sources plus a separate estimate.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	const key = "timeseries/two-scenes"
	conf := timeseries.Config{StatusKey: s4wave_timeseries.StatusKey(), Encoding: encoding(0.001, 0.1)}
	store, rec, err := openStore(ctx, tb.Engine, key, conf)
	if err != nil {
		t.Fatal(err)
	}
	base := time.UnixMilli(10_000).UTC()
	cam := &posetrack.Pose{
		FrameKey:       "frame/rover",
		Source:         "cam-ceiling",
		Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 1.0, Y: 0.5, Z: 0.0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt:     timestamppb.New(base),
		Confidence:     new(0.92),
		CalibrationRev: "cal-1",
	}
	odom := &posetrack.Pose{
		FrameKey:       "frame/rover",
		Source:         "rover-odom",
		Transform:      &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 1.5, Y: 0.5, Z: 0.0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt:     timestamppb.New(base),
		CalibrationRev: "",
	}
	est := &posetrack.PoseEstimate{
		FrameKey:   "frame/rover",
		Source:     "est/fused",
		Rule:       "prefer-calibrated",
		Transform:  &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 1.0, Y: 0.5, Z: 0.0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
		CapturedAt: timestamppb.New(base),
		Inputs: []*posetrack.PoseEstimateInput{
			{FrameKey: "frame/rover", Source: "cam-ceiling", CapturedAt: timestamppb.New(base), CalibrationRev: "cal-1"},
			{FrameKey: "frame/rover", Source: "rover-odom", CapturedAt: timestamppb.New(base), CalibrationRev: ""},
		},
	}
	if err := rec.applyUnit([]*posetrack.Pose{cam, odom}, []*posetrack.PoseEstimate{est}); err != nil {
		t.Fatalf("apply unit: %v", err)
	}
	if _, err := timeseries.CommitStores(ctx, tb.Engine, store); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Reopen read-only in two different reference frames after 4 s signal loss and verify seqno unchanged.
	seqBefore, err := tb.WorldState.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("seq before: %v", err)
	}
	pinned := base.Add(4 * time.Second)
	labOffset := &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{X: 10, Y: 0, Z: 0}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1}
	var cmpLab, cmpBench *posetrack.PoseComparison
	err = world.ExecTransaction(ctx, tb.Engine, false, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_timeseries.Access(ctx, ws, key, func(kv kvtx.Tx) error {
			r := timeseries.NewReader(kv)
			var readErr error
			cmpLab, readErr = CompareAtInReference(ctx, r, "frame/rover", "scene/lab/root", labOffset, pinned)
			if readErr != nil {
				return readErr
			}
			cmpBench, readErr = CompareAtInReference(ctx, r, "frame/rover", "frame/bench", s4wave_scene.IdentityTransform(), pinned)
			return readErr
		})
	})
	if err != nil {
		t.Fatalf("read-only compare: %v", err)
	}
	seqAfter, err := tb.WorldState.GetSeqno(ctx)
	if err != nil {
		t.Fatalf("seq after: %v", err)
	}
	if seqAfter != seqBefore {
		t.Fatalf("read-only persisted comparison mutated World seqno: %d -> %d", seqBefore, seqAfter)
	}

	// Verify both reference frames report stale status, 4.0 s age, distinct positions, and missing calibration.
	if len(cmpLab.GetObservations()) != 2 || len(cmpLab.GetEstimates()) != 1 {
		t.Fatalf("lab counts: obs=%d est=%d", len(cmpLab.GetObservations()), len(cmpLab.GetEstimates()))
	}
	if cmpLab.GetObservations()[0].GetStatus() != posetrack.ObservationStatus_OBSERVATION_STATUS_STALE || cmpLab.GetObservations()[0].GetAgeMs() != 4000 {
		t.Fatalf("expected stale 4000 ms, got %v %d", cmpLab.GetObservations()[0].GetStatus(), cmpLab.GetObservations()[0].GetAgeMs())
	}
	if math.Abs(cmpLab.GetObservations()[0].GetTransform().GetPosition().GetX()-11.0) > 1e-2 || math.Abs(cmpBench.GetObservations()[0].GetTransform().GetPosition().GetX()-1.0) > 1e-2 {
		t.Fatalf("positions mismatch: lab=%v bench=%v", cmpLab.GetObservations()[0].GetTransform().GetPosition().GetX(), cmpBench.GetObservations()[0].GetTransform().GetPosition().GetX())
	}
	if !cmpLab.GetMissingCalibration() || !cmpBench.GetMissingCalibration() {
		t.Fatal("expected missing calibration warning in both scenes")
	}
}
