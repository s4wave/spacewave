package core_poserecorder

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/storage"
	"github.com/s4wave/spacewave/core/timeseries"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
)

// Series labels. Each observation or estimate stream has seven transform
// series and an optional confidence series. Legacy unnamed single-source
// observations omit optional metadata labels so existing readers see the same
// seven series.
const (
	// FrameLabel names the SpatialFrame a series belongs to.
	FrameLabel = "frame"
	// ComponentLabel names the series' component of the transform or metadata.
	ComponentLabel = "component"
	// SourceLabel names the source or estimator that produced the series.
	SourceLabel = "source"
	// KindLabel distinguishes separate estimates ("estimate") from raw
	// observations (omitted).
	KindLabel = "kind"
	// KindEstimate is the KindLabel value for separate PoseEstimate series.
	KindEstimate = "estimate"
	// CalibrationRevLabel records the calibration revision applied to an
	// observation; omitted when calibration is missing.
	CalibrationRevLabel = "calibration_rev"
	// RuleLabel records the fusion or selection rule of a PoseEstimate.
	RuleLabel = "rule"
	// InputsLabel encodes the raw input sources linked by a PoseEstimate.
	InputsLabel = "inputs"
	// FlowgraphLabel records the Flowgraph key of a PoseEstimate's producer.
	FlowgraphLabel = "flowgraph"
	// NodeLabel records the node ID of a PoseEstimate's producer.
	NodeLabel = "node"
	// ConfidenceComponent is the ComponentLabel value for optional confidence.
	ConfidenceComponent = "confidence"
)

// Components are the ComponentLabel values for a transform, positions first.
var Components = [7]string{"x", "y", "z", "qx", "qy", "qz", "qw"}

// staleAfterMs is how long a stream with no new pose holds its last pose
// before the recorder marks a gap, by the track's capture clock.
const staleAfterMs = 1000

// confidenceTolerance is the fitted encoding tolerance for confidence values.
const confidenceTolerance = 0.001

// streamKey identifies one observation or estimate stream within the store.
type streamKey struct {
	// frame is the SpatialFrame key.
	frame string
	// source is the observation source or estimator identifier.
	source string
	// kind is empty for raw observations and KindEstimate for estimates.
	kind string
}

// streamMeta holds the low-cardinality metadata labels for one stream's active
// series set.
type streamMeta struct {
	// calibrationRev is the calibration revision, or empty when missing.
	calibrationRev string
	// rule is the estimate's rule name.
	rule string
	// inputs is the encoded linked inputs string for an estimate.
	inputs string
	// flowgraph is the estimate producer's Flowgraph key.
	flowgraph string
	// node is the estimate producer's node ID.
	node string
}

// recorder appends observations and separate estimates from pose track
// subscriptions to a store. One goroutine calls it.
//
// The recorder marks gaps by capture time, never by its own clock. Its clock
// is the latest capture time any stream reached. A stream that reached no pose
// for staleAfterMs of that clock gets a stale marker at its last pose plus
// staleAfterMs, placed when the clock first passes it. Every marker is then
// later than the clock was at any earlier commit, so the store accepts it.
type recorder struct {
	// store receives the samples.
	store *timeseries.Store
	// streams is the state of each (frame, source, kind) stream seen.
	streams map[streamKey]*recordedStream
	// clock is the latest capture time, in Unix milliseconds, of any record.
	clock int64
}

// recordedStream is one stream's active series set and latest sample state.
type recordedStream struct {
	// key identifies this stream's frame, source and kind.
	key streamKey
	// meta is the metadata labels of the active series set.
	meta streamMeta
	// series are the stream's seven transform label sets, in Components order.
	series [7]labels.Labels
	// confidenceSeries is the stream's optional confidence label set.
	confidenceSeries labels.Labels
	// hasConfidence reports whether the confidence series currently holds a
	// non-gap value.
	hasConfidence bool
	// last is the time of the stream's latest sample or stale marker.
	last int64
	// gap is set once a stale marker follows the stream's latest pose.
	gap bool
	// q is the latest quaternion stored, to keep its sign continuous.
	q [4]float64
}

// newRecorder constructs a recorder appending to store.
func newRecorder(store *timeseries.Store) *recorder {
	return &recorder{store: store, streams: make(map[streamKey]*recordedStream)}
}

// encoding returns the encoding of the series lset for the tolerances: a
// fitted position within position meters of each coordinate, fitted confidence
// within confidenceTolerance, and fitted quaternion components that keep the
// orientation within angle degrees.
//
// Two unit quaternions a distance d apart turn by about 2d radians, and four
// components each within e are at most 2e apart, so each component keeps a
// quarter of the angle in radians.
func encoding(position, angle float64) func(labels.Labels) timeseries.Encoding {
	pos := timeseries.FittedEncoding(position)
	conf := timeseries.FittedEncoding(confidenceTolerance)
	rot := timeseries.FittedEncoding(angle * math.Pi / 180 / 4)
	return func(lset labels.Labels) timeseries.Encoding {
		switch lset.Get(ComponentLabel) {
		case "x", "y", "z":
			return pos
		case ConfidenceComponent:
			return conf
		default:
			return rot
		}
	}
}

// resume marks a gap just after the committed history in every stream it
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

	// Collect each distinct (streamKey, streamMeta) variant and whether it had
	// a confidence series in the committed table.
	type variant struct {
		key  streamKey
		meta streamMeta
	}
	seen := make(map[variant]bool)
	variants := make([]variant, 0)
	for _, lset := range table.LabelsFrom(0) {
		frame := lset.Get(FrameLabel)
		if frame == "" {
			continue
		}
		v := variant{
			key: streamKey{
				frame:  frame,
				source: lset.Get(SourceLabel),
				kind:   lset.Get(KindLabel),
			},
			meta: streamMeta{
				calibrationRev: lset.Get(CalibrationRevLabel),
				rule:           lset.Get(RuleLabel),
				inputs:         lset.Get(InputsLabel),
				flowgraph:      lset.Get(FlowgraphLabel),
				node:           lset.Get(NodeLabel),
			},
		}
		if _, exists := seen[v]; !exists {
			variants = append(variants, v)
		}
		if lset.Get(ComponentLabel) == ConfidenceComponent {
			seen[v] = true
		} else if _, exists := seen[v]; !exists {
			seen[v] = false
		}
	}

	// Mark each committed variant once at the first time the store accepts.
	r.clock = floor + 1
	for _, v := range variants {
		s := newRecordedStream(v.key, v.meta)
		s.hasConfidence = seen[v]
		if err := r.mark(s, r.clock); err != nil {
			return err
		}
		r.streams[v.key] = s
	}
	return nil
}

// apply appends the raw observations one unit of the track changed.
func (r *recorder) apply(poses []*posetrack.Pose) error {
	return r.applyUnit(poses, nil)
}

// applyUnit appends raw observations and separate estimates from one track
// unit. Each (frame, source, kind) stream appends independently so neither
// competing trackers nor estimates overwrite one another.
func (r *recorder) applyUnit(poses []*posetrack.Pose, estimates []*posetrack.PoseEstimate) error {
	// Advance the clock to the newest capture time across observations and estimates.
	for _, pose := range poses {
		r.clock = max(r.clock, pose.GetCapturedAt().AsTime().UnixMilli())
	}
	for _, est := range estimates {
		r.clock = max(r.clock, est.GetCapturedAt().AsTime().UnixMilli())
	}

	// Append each raw observation and each separate estimate.
	for _, pose := range poses {
		if err := r.appendPose(pose); err != nil {
			return err
		}
	}
	for _, est := range estimates {
		if err := r.appendEstimate(est); err != nil {
			return err
		}
	}

	// Mark each stream the clock has left behind.
	for _, s := range r.streams {
		if !s.gap && s.last+staleAfterMs <= r.clock {
			if err := r.mark(s, s.last+staleAfterMs); err != nil {
				return err
			}
		}
	}
	return nil
}

// end marks a gap after every stream's latest sample when the track ends, at
// the clock, since the next subscription may start anywhere after it.
func (r *recorder) end() error {
	for _, s := range r.streams {
		if !s.gap {
			if err := r.mark(s, max(r.clock, s.last)+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendPose appends one raw observation's transform and optional confidence.
func (r *recorder) appendPose(pose *posetrack.Pose) error {
	key := streamKey{frame: pose.GetFrameKey(), source: pose.GetSource()}
	meta := streamMeta{calibrationRev: pose.GetCalibrationRev()}
	return r.appendSample(key, meta, pose.GetTransform(), pose.GetCapturedAt().AsTime().UnixMilli(), pose.Confidence)
}

// appendEstimate appends one separate estimate's transform, optional
// confidence, and linked metadata without touching any raw observation stream.
func (r *recorder) appendEstimate(est *posetrack.PoseEstimate) error {
	key := streamKey{frame: est.GetFrameKey(), source: est.GetSource(), kind: KindEstimate}
	meta := streamMeta{
		rule:      est.GetRule(),
		inputs:    encodeEstimateInputs(est.GetFrameKey(), est.GetInputs()),
		flowgraph: est.GetFlowgraphKey(),
		node:      est.GetNodeId(),
	}
	return r.appendSample(key, meta, est.GetTransform(), est.GetCapturedAt().AsTime().UnixMilli(), est.Confidence)
}

// appendSample appends one transform and optional confidence to the stream
// identified by key and meta. When meta changes on an active stream (for
// example, a calibration revision change or loss of calibration), the prior
// series set receives a stale marker before switching to the new label set.
func (r *recorder) appendSample(
	key streamKey,
	meta streamMeta,
	tr *s4wave_scene.Transform,
	t int64,
	confidence *float64,
) error {
	// Skip a sample no later than the stream's latest sample.
	s, err := r.stream(key, meta, t)
	if err != nil {
		return err
	}
	if t <= s.last {
		return nil
	}

	// Keep the quaternion's sign continuous: q and -q are one orientation,
	// and a flip would cost a knot in every component.
	p, o := tr.GetPosition(), tr.GetOrientation()
	q := [4]float64{o.GetX(), o.GetY(), o.GetZ(), o.GetW()}
	if q[0]*s.q[0]+q[1]*s.q[1]+q[2]*s.q[2]+q[3]*s.q[3] < 0 {
		q = [4]float64{-q[0], -q[1], -q[2], -q[3]}
	}
	values := [7]float64{p.GetX(), p.GetY(), p.GetZ(), q[0], q[1], q[2], q[3]}

	// Skip a pose with a non-finite component so no series takes part of it.
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
	}
	if confidence != nil && (math.IsNaN(*confidence) || math.IsInf(*confidence, 0)) {
		confidence = nil
	}

	// Append all seven transform components and record confidence or its absence.
	if err := r.appendAll(s, t, values); err != nil {
		return err
	}
	if err := r.appendConfidence(s, t, confidence); err != nil {
		return err
	}
	s.last, s.gap, s.q = t, false, q
	return nil
}

// appendConfidence records a numeric confidence sample when reported, or marks
// a gap in the confidence series when a previously confident source stops
// reporting confidence.
func (r *recorder) appendConfidence(s *recordedStream, t int64, confidence *float64) error {
	// Append the reported confidence value.
	if confidence != nil {
		err := r.store.Append(s.confidenceSeries, t, *confidence)
		if errors.Is(err, storage.ErrOutOfOrderSample) {
			return nil
		}
		if err != nil {
			return errors.Wrapf(err, "append %s", s.confidenceSeries)
		}
		s.hasConfidence = true
		return nil
	}

	// Mark a gap only if the stream previously recorded confidence.
	if !s.hasConfidence {
		return nil
	}
	stale := math.Float64frombits(value.StaleNaN)
	err := r.store.Append(s.confidenceSeries, t, stale)
	if errors.Is(err, storage.ErrOutOfOrderSample) {
		return nil
	}
	if err != nil {
		return errors.Wrapf(err, "append %s", s.confidenceSeries)
	}
	s.hasConfidence = false
	return nil
}

// mark appends a stale marker to each of the stream's series at t.
func (r *recorder) mark(s *recordedStream, t int64) error {
	// Mark all seven transform components stale.
	stale := math.Float64frombits(value.StaleNaN)
	if err := r.appendAll(s, t, [7]float64{stale, stale, stale, stale, stale, stale, stale}); err != nil {
		return err
	}

	// Mark the confidence series stale too when it held an active value.
	if s.hasConfidence {
		err := r.store.Append(s.confidenceSeries, t, stale)
		if err != nil && !errors.Is(err, storage.ErrOutOfOrderSample) {
			return errors.Wrapf(err, "append %s", s.confidenceSeries)
		}
		s.hasConfidence = false
	}
	s.last, s.gap = t, true
	return nil
}

// appendAll appends one value to each of the stream's transform series at t. A
// time the store has already committed past, as after a restart, appends
// nothing.
func (r *recorder) appendAll(s *recordedStream, t int64, values [7]float64) error {
	for i, lset := range s.series {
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

// stream returns the active stream for key and meta, closing the old label set
// with a gap when meta changes at time t.
func (r *recorder) stream(key streamKey, meta streamMeta, t int64) (*recordedStream, error) {
	// Return the existing stream when its metadata labels are unchanged.
	if s, ok := r.streams[key]; ok {
		if s.meta == meta {
			return s, nil
		}
		if t <= s.last {
			return s, nil
		}
		if !s.gap {
			if err := r.mark(s, t); err != nil {
				return nil, err
			}
		}
		next := newRecordedStream(key, meta)
		next.last = s.last - 1
		next.q = s.q
		r.streams[key] = next
		return next, nil
	}

	// Start a new stream on first sight.
	s := newRecordedStream(key, meta)
	r.streams[key] = s
	return s, nil
}

// newRecordedStream constructs a recordedStream with its component label sets.
func newRecordedStream(key streamKey, meta streamMeta) *recordedStream {
	s := &recordedStream{
		key:              key,
		meta:             meta,
		confidenceSeries: streamLabels(key, meta, ConfidenceComponent),
		gap:              true,
	}
	for i, c := range Components {
		s.series[i] = streamLabels(key, meta, c)
	}
	return s
}

// streamLabels builds the sorted Prometheus label set for one component of a
// stream, omitting empty optional labels so legacy unnamed single-source
// recordings keep only frame and component.
func streamLabels(key streamKey, meta streamMeta, component string) labels.Labels {
	// Start with the required frame and component labels.
	pairs := make([]string, 0, 16)
	pairs = append(pairs, FrameLabel, key.frame, ComponentLabel, component)

	// Append each non-empty optional observation and estimate label.
	optional := [][2]string{
		{SourceLabel, key.source},
		{KindLabel, key.kind},
		{CalibrationRevLabel, meta.calibrationRev},
		{RuleLabel, meta.rule},
		{InputsLabel, meta.inputs},
		{FlowgraphLabel, meta.flowgraph},
		{NodeLabel, meta.node},
	}
	for _, kv := range optional {
		if kv[1] != "" {
			pairs = append(pairs, kv[0], kv[1])
		}
	}
	return labels.FromStrings(pairs...)
}

// encodeEstimateInputs encodes an estimate's linked input references into a
// deterministic low-cardinality label value.
func encodeEstimateInputs(estimateFrame string, inputs []*posetrack.PoseEstimateInput) string {
	// Return empty when the estimate links no inputs.
	if len(inputs) == 0 {
		return ""
	}

	// Format each input cleanly and sort for deterministic label stability.
	parts := make([]string, 0, len(inputs))
	for _, in := range inputs {
		src := escapeInputToken(in.GetSource())
		if fk := in.GetFrameKey(); fk != "" && fk != estimateFrame {
			parts = append(parts, escapeInputToken(fk)+"@"+src)
		} else {
			parts = append(parts, src)
		}
	}
	slices.SortFunc(parts, cmp.Compare)
	return strings.Join(parts, ",")
}

// decodeEstimateInputs decodes the InputsLabel value back into input links.
func decodeEstimateInputs(estimateFrame, encoded string) []*posetrack.PoseEstimateInput {
	// Return nil when no inputs were encoded.
	if encoded == "" {
		return nil
	}

	// Split and unescape each frame/source reference.
	parts := strings.Split(encoded, ",")
	out := make([]*posetrack.PoseEstimateInput, 0, len(parts))
	for _, part := range parts {
		if framePart, srcPart, hasAt := strings.Cut(part, "@"); hasAt {
			out = append(out, &posetrack.PoseEstimateInput{
				FrameKey: unescapeInputToken(framePart),
				Source:   unescapeInputToken(srcPart),
			})
		} else {
			out = append(out, &posetrack.PoseEstimateInput{
				FrameKey: estimateFrame,
				Source:   unescapeInputToken(part),
			})
		}
	}
	return out
}

// escapeInputToken escapes characters reserved by encodeEstimateInputs.
func escapeInputToken(s string) string {
	r := strings.NewReplacer("%", "%25", ",", "%2C", "@", "%40")
	return r.Replace(s)
}

// unescapeInputToken reverses escapeInputToken.
func unescapeInputToken(s string) string {
	r := strings.NewReplacer("%40", "@", "%2C", ",", "%25", "%")
	return r.Replace(s)
}
