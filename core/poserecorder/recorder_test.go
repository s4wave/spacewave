package core_poserecorder

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/kvtx"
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
