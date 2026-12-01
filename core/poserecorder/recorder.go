package core_poserecorder

import (
	"context"
	"math"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/storage"
	"github.com/s4wave/spacewave/core/timeseries"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
)

// Series labels. Each frame the track moves has seven series, all labelled
// with its frame key: three position coordinates in meters and four unit
// quaternion components.
const (
	// FrameLabel names the SpatialFrame a series belongs to.
	FrameLabel = "frame"
	// ComponentLabel names the series' component of the frame's transform.
	ComponentLabel = "component"
)

// Components are the ComponentLabel values, positions first.
var Components = [7]string{"x", "y", "z", "qx", "qy", "qz", "qw"}

// staleAfterMs is how long a frame with no new pose holds its last pose
// before the recorder marks a gap, by the track's capture clock.
const staleAfterMs = 1000

// recorder appends the poses of one pose track subscription after another to
// a store. One goroutine calls it.
//
// The recorder marks gaps by capture time, never by its own clock. Its clock
// is the latest capture time any frame reached. A frame that reached no pose
// for staleAfterMs of that clock gets a stale marker at its last pose plus
// staleAfterMs, placed when the clock first passes it. Every marker is then
// later than the clock was at any earlier commit, so the store accepts it.
type recorder struct {
	// store receives the samples.
	store *timeseries.Store
	// frames is the state of each frame the recorder has seen, by key.
	frames map[string]*recordedFrame
	// clock is the latest capture time, in Unix milliseconds, of any pose.
	clock int64
}

// recordedFrame is one frame's series and its latest sample.
type recordedFrame struct {
	// series are the frame's seven label sets, in Components order.
	series [7]labels.Labels
	// last is the time of the frame's latest sample or stale marker.
	last int64
	// gap is set once a stale marker follows the frame's latest pose.
	gap bool
	// q is the latest quaternion stored, to keep its sign continuous.
	q [4]float64
}

// newRecorder constructs a recorder appending to store.
func newRecorder(store *timeseries.Store) *recorder {
	return &recorder{store: store, frames: make(map[string]*recordedFrame)}
}

// encoding returns the encoding of the series lset for the tolerances: a
// fitted position within position meters of each coordinate, and fitted
// quaternion components that keep the orientation within angle degrees.
//
// Two unit quaternions a distance d apart turn by about 2d radians, and four
// components each within e are at most 2e apart, so each component keeps a
// quarter of the angle in radians.
func encoding(position, angle float64) func(labels.Labels) timeseries.Encoding {
	pos := timeseries.FittedEncoding(position)
	rot := timeseries.FittedEncoding(angle * math.Pi / 180 / 4)
	return func(lset labels.Labels) timeseries.Encoding {
		switch lset.Get(ComponentLabel) {
		case "x", "y", "z":
			return pos
		default:
			return rot
		}
	}
}

// resume marks a gap just after the committed history in every frame it
// names, and starts the clock there. The last writer's open window is lost,
// so without the marker a reader would draw a line across the outage.
func (r *recorder) resume(ctx context.Context, reader *timeseries.Reader) error {
	// Find where the committed history ends; an empty object needs no marker.
	floor, ok, err := reader.LastSegmentMaxTime(ctx)
	if err != nil || !ok {
		return err
	}
	table, err := reader.Table(ctx)
	if err != nil {
		return err
	}

	// Mark each frame once, at the first time the store accepts.
	r.clock = floor + 1
	for _, lset := range table.LabelsFrom(0) {
		key := lset.Get(FrameLabel)
		if _, seen := r.frames[key]; seen || key == "" {
			continue
		}
		if err := r.mark(r.frame(key), r.clock); err != nil {
			return err
		}
	}
	return nil
}

// apply appends the poses one unit of the track changed.
func (r *recorder) apply(poses []*posetrack.Pose) error {
	// Advance the clock to the newest capture time.
	for _, pose := range poses {
		r.clock = max(r.clock, pose.GetCapturedAt().AsTime().UnixMilli())
	}

	// Append each pose later than its frame's latest sample.
	for _, pose := range poses {
		if err := r.appendPose(pose); err != nil {
			return err
		}
	}

	// Mark each frame the clock has left behind.
	for _, f := range r.frames {
		if !f.gap && f.last+staleAfterMs <= r.clock {
			if err := r.mark(f, f.last+staleAfterMs); err != nil {
				return err
			}
		}
	}
	return nil
}

// end marks a gap after every frame's latest pose when the track ends, at the
// clock, since the next subscription may start anywhere after it.
func (r *recorder) end() error {
	for _, f := range r.frames {
		if !f.gap {
			if err := r.mark(f, max(r.clock, f.last)+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendPose appends one pose's seven samples, unless the frame already has
// a sample as late or the pose is not finite. A keyframe repeats the poses of
// frames that did not move.
func (r *recorder) appendPose(pose *posetrack.Pose) error {
	// Skip a pose no later than the frame's latest sample.
	f := r.frame(pose.GetFrameKey())
	t := pose.GetCapturedAt().AsTime().UnixMilli()
	if t <= f.last {
		return nil
	}

	// Keep the quaternion's sign continuous: q and -q are one orientation,
	// and a flip would cost a knot in every component.
	tr := pose.GetTransform()
	p, o := tr.GetPosition(), tr.GetOrientation()
	q := [4]float64{o.GetX(), o.GetY(), o.GetZ(), o.GetW()}
	if q[0]*f.q[0]+q[1]*f.q[1]+q[2]*f.q[2]+q[3]*f.q[3] < 0 {
		q = [4]float64{-q[0], -q[1], -q[2], -q[3]}
	}
	values := [7]float64{p.GetX(), p.GetY(), p.GetZ(), q[0], q[1], q[2], q[3]}

	// Skip a pose with a non-finite component, as a degenerate tag estimate
	// gives: the store refuses Inf, reads NaN as a gap, and refusing it after
	// some series took their sample would split the pose across series. The
	// frame keeps its latest pose until a finite one arrives.
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
	}
	if err := r.appendAll(f, t, values); err != nil {
		return err
	}
	f.last, f.gap, f.q = t, false, q
	return nil
}

// mark appends a stale marker to each of the frame's series at t.
func (r *recorder) mark(f *recordedFrame, t int64) error {
	stale := math.Float64frombits(value.StaleNaN)
	if err := r.appendAll(f, t, [7]float64{stale, stale, stale, stale, stale, stale, stale}); err != nil {
		return err
	}
	f.last, f.gap = t, true
	return nil
}

// appendAll appends one value to each of the frame's series at t. A time the
// store has already committed past, as after a restart, appends nothing.
func (r *recorder) appendAll(f *recordedFrame, t int64, values [7]float64) error {
	for i, lset := range f.series {
		err := r.store.Append(lset, t, values[i])
		if errors.Is(err, storage.ErrOutOfOrderSample) {
			return nil
		}
		if err != nil {
			return errors.Wrapf(err, "append %s", lset)
		}
	}
	return nil
}

// frame returns the state of the frame key, creating it on first sight.
func (r *recorder) frame(key string) *recordedFrame {
	// Return a frame seen before, or start one with its series labelled.
	if f, ok := r.frames[key]; ok {
		return f
	}
	f := &recordedFrame{gap: true}
	for i, c := range Components {
		f.series[i] = labels.FromStrings(FrameLabel, key, ComponentLabel, c)
	}
	r.frames[key] = f
	return f
}
