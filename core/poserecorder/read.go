package core_poserecorder

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/s4wave/spacewave/core/timeseries"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
)

// sampledSeries holds the reconstructed value, last observed timestamp and gap
// state for one component series at a pinned time.
type sampledSeries struct {
	// ok is true when at least one valued sample exists at or before pinnedMs.
	ok bool
	// value is the evaluated float value at pinnedMs (or the last reliable value
	// prior to a gap).
	value float64
	// observedAt is the timestamp in Unix milliseconds of the last valued knot
	// at or before pinnedMs.
	observedAt int64
	// gapped is true when a stale gap marker occurred after observedAt and at or
	// before pinnedMs.
	gapped bool
}

// ReadSnapshotAt reads all persisted raw observations and separate estimates
// for frameKey from r at pinnedAt. When a source went silent before pinnedAt,
// its last reliable observation before the gap is preserved with its true
// capture timestamp so callers can inspect its age without inventing a current
// position.
func ReadSnapshotAt(
	ctx context.Context,
	r *timeseries.Reader,
	frameKey string,
	pinnedAt time.Time,
) ([]*posetrack.Pose, []*posetrack.PoseEstimate, error) {
	observations, estimates, _, err := readSnapshotAt(ctx, r, frameKey, pinnedAt)
	return observations, estimates, err
}

// CompareAt evaluates all persisted source observations and separate estimates
// for frameKey at pinnedAt, returning the PoseComparison shared by Scene views
// and text readouts.
func CompareAt(
	ctx context.Context,
	r *timeseries.Reader,
	frameKey string,
	pinnedAt time.Time,
) (*posetrack.PoseComparison, error) {
	// Read the snapshot and gap flags in one pass over the frame's series.
	observations, estimates, gapped, err := readSnapshotAt(ctx, r, frameKey, pinnedAt)
	if err != nil {
		return nil, err
	}

	// Build the comparison and mark any stream behind a recorded gap as stale.
	comparison := posetrack.CompareAt(frameKey, pinnedAt, observations, estimates, staleAfterMs*time.Millisecond)
	for _, obs := range comparison.GetObservations() {
		if gapped[streamKey{frame: frameKey, source: obs.GetSource()}] && obs.GetStatus() == posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
			obs.Status = posetrack.ObservationStatus_OBSERVATION_STATUS_STALE
		}
	}
	for _, est := range comparison.GetEstimates() {
		if gapped[streamKey{frame: frameKey, source: est.GetSource(), kind: KindEstimate}] && est.GetStatus() == posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
			est.Status = posetrack.ObservationStatus_OBSERVATION_STATUS_STALE
		}
	}
	return comparison, nil
}

// CompareAtInReference evaluates all persisted source observations and separate
// estimates for frameKey at pinnedAt expressed in referenceFrameKey without
// mutating stored records.
func CompareAtInReference(
	ctx context.Context,
	r *timeseries.Reader,
	frameKey string,
	referenceFrameKey string,
	parentToRef *s4wave_scene.Transform,
	pinnedAt time.Time,
) (*posetrack.PoseComparison, error) {
	// Read the snapshot and gap flags in one pass over the frame's series.
	observations, estimates, gapped, err := readSnapshotAt(ctx, r, frameKey, pinnedAt)
	if err != nil {
		return nil, err
	}

	// Build the reference-frame comparison and mark gapped streams stale.
	comparison, err := posetrack.CompareAtInReference(
		frameKey,
		referenceFrameKey,
		parentToRef,
		pinnedAt,
		observations,
		estimates,
		staleAfterMs*time.Millisecond,
	)
	if err != nil {
		return nil, err
	}
	for _, obs := range comparison.GetObservations() {
		if gapped[streamKey{frame: frameKey, source: obs.GetSource()}] && obs.GetStatus() == posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
			obs.Status = posetrack.ObservationStatus_OBSERVATION_STATUS_STALE
		}
	}
	for _, est := range comparison.GetEstimates() {
		if gapped[streamKey{frame: frameKey, source: est.GetSource(), kind: KindEstimate}] && est.GetStatus() == posetrack.ObservationStatus_OBSERVATION_STATUS_OBSERVED {
			est.Status = posetrack.ObservationStatus_OBSERVATION_STATUS_STALE
		}
	}
	return comparison, nil
}

// readSnapshotAt reads every persisted observation and separate estimate for
// frameKey at pinnedAt along with the set of streams currently behind a gap.
func readSnapshotAt(
	ctx context.Context,
	r *timeseries.Reader,
	frameKey string,
	pinnedAt time.Time,
) ([]*posetrack.Pose, []*posetrack.PoseEstimate, map[streamKey]bool, error) {
	// Match all series belonging to frameKey in the committed series table.
	table, err := r.Table(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	matched := timeseries.MatchSeries(labels.FromStrings(FrameLabel, frameKey), table, nil)
	if len(matched) == 0 {
		return nil, nil, nil, nil
	}

	// Select samples covering all matched series in one read pass.
	pinnedMs := pinnedAt.UnixMilli()
	series, err := r.Select(ctx, math.MinInt64, math.MaxInt64, matched)
	if err != nil {
		return nil, nil, nil, err
	}

	// Group sampled components by their full (streamKey, streamMeta) variant.
	type variant struct {
		key  streamKey
		meta streamMeta
	}
	type variantSamples struct {
		components [7]sampledSeries
		confidence sampledSeries
	}
	byVariant := make(map[variant]*variantSamples)
	for _, s := range series {
		lset := s.Labels()
		v := variant{
			key: streamKey{
				frame:  lset.Get(FrameLabel),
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
		bucket := byVariant[v]
		if bucket == nil {
			bucket = &variantSamples{}
			byVariant[v] = bucket
		}
		comp := lset.Get(ComponentLabel)
		sampled, err := evaluateSeriesAt(s.Iterator(nil), pinnedMs)
		if err != nil {
			return nil, nil, nil, errors.Wrapf(err, "read series %s", lset)
		}
		if comp == ConfidenceComponent {
			bucket.confidence = sampled
			continue
		}
		for i, name := range Components {
			if comp == name {
				bucket.components[i] = sampled
				break
			}
		}
	}

	// For each (frame, source, kind) stream, pick the metadata variant whose
	// newest observation at or before pinnedMs is latest.
	type resolvedVariant struct {
		meta       streamMeta
		transform  *s4wave_scene.Transform
		observedAt int64
		confidence *float64
		gapped     bool
	}
	bestByStream := make(map[streamKey]resolvedVariant)
	for v, bucket := range byVariant {
		tr, observedAt, gapped, ok := buildTransform(bucket.components)
		if !ok {
			continue
		}
		var conf *float64
		if bucket.confidence.ok && (!bucket.confidence.gapped || (gapped && bucket.confidence.observedAt == observedAt)) {
			conf = new(bucket.confidence.value)
		}
		prev, exists := bestByStream[v.key]
		if exists && prev.observedAt > observedAt {
			continue
		}
		if exists && prev.observedAt == observedAt && !prev.gapped && gapped {
			continue
		}
		bestByStream[v.key] = resolvedVariant{
			meta:       v.meta,
			transform:  tr,
			observedAt: observedAt,
			confidence: conf,
			gapped:     gapped,
		}
	}

	// Collect raw observations and track which streams ended in a gap.
	observations := make([]*posetrack.Pose, 0, len(bestByStream))
	obsBySource := make(map[string]*posetrack.Pose, len(bestByStream))
	gapped := make(map[streamKey]bool, len(bestByStream))
	for key, res := range bestByStream {
		if res.gapped {
			gapped[key] = true
		}
		if key.kind == KindEstimate {
			continue
		}
		pose := &posetrack.Pose{
			FrameKey:       key.frame,
			Source:         key.source,
			Transform:      res.transform,
			CapturedAt:     timestamppb.New(time.UnixMilli(res.observedAt)),
			Confidence:     res.confidence,
			CalibrationRev: res.meta.calibrationRev,
		}
		observations = append(observations, pose)
		obsBySource[key.source] = pose
	}

	// Collect separate estimates and link each input to its observed metadata.
	estimates := make([]*posetrack.PoseEstimate, 0)
	for key, res := range bestByStream {
		if key.kind != KindEstimate {
			continue
		}
		inputs := decodeEstimateInputs(key.frame, res.meta.inputs)
		for _, in := range inputs {
			if srcObs, ok := obsBySource[in.GetSource()]; ok && (in.GetFrameKey() == "" || in.GetFrameKey() == key.frame) {
				in.CapturedAt = srcObs.GetCapturedAt().CloneVT()
				in.CalibrationRev = srcObs.GetCalibrationRev()
			}
		}
		estimates = append(estimates, &posetrack.PoseEstimate{
			FrameKey:     key.frame,
			Source:       key.source,
			Transform:    res.transform,
			CapturedAt:   timestamppb.New(time.UnixMilli(res.observedAt)),
			Confidence:   res.confidence,
			Inputs:       inputs,
			Rule:         res.meta.rule,
			FlowgraphKey: res.meta.flowgraph,
			NodeId:       res.meta.node,
		})
	}
	slices.SortFunc(observations, func(a, b *posetrack.Pose) int {
		return cmp.Compare(a.GetSource(), b.GetSource())
	})
	slices.SortFunc(estimates, func(a, b *posetrack.PoseEstimate) int {
		return cmp.Compare(a.GetSource(), b.GetSource())
	})
	return observations, estimates, gapped, nil
}

// evaluateSeriesAt evaluates one fitted or XOR series at pinnedMs, returning
// either the interpolated/held value at pinnedMs or the last reliable value
// before a gap with gapped=true. It fails when a chunk does not decode, since
// the samples read before that are not the latest ones.
func evaluateSeriesAt(it chunkenc.Iterator, pinnedMs int64) (sampledSeries, error) {
	// Track the last valued knot at or before pinnedMs and the first valued knot after.
	var lastValT, nextT int64
	var lastVal, nextVal float64
	var haveVal, gapped, haveNextVal bool
	for it.Next() == chunkenc.ValFloat {
		ts, v := it.At()
		isGap := value.IsStaleNaN(v) || math.IsNaN(v)
		if ts <= pinnedMs {
			if isGap {
				gapped = true
			} else {
				lastValT, lastVal, haveVal, gapped = ts, v, true, false
			}
			continue
		}
		if !isGap {
			nextT, nextVal, haveNextVal = ts, v, true
		}
		break
	}
	if err := it.Err(); err != nil {
		return sampledSeries{}, err
	}
	if !haveVal {
		return sampledSeries{}, nil
	}

	// Interpolate linearly when pinnedMs lies between two valued knots with
	// no intervening gap; the stream actively covers pinnedMs so observedAt is
	// pinnedMs. Otherwise hold lastVal at lastValT.
	val := lastVal
	observedAt := lastValT
	if !gapped && haveNextVal && nextT > lastValT {
		val = lastVal + ((nextVal - lastVal) * float64(pinnedMs-lastValT) / float64(nextT-lastValT))
		observedAt = pinnedMs
	}
	return sampledSeries{
		ok:         true,
		value:      val,
		observedAt: observedAt,
		gapped:     gapped,
	}, nil
}

// buildTransform assembles a normalized Transform from seven sampled
// components.
func buildTransform(components [7]sampledSeries) (*s4wave_scene.Transform, int64, bool, bool) {
	// Require all seven transform components to have at least one sample.
	var observedAt int64
	var gapped bool
	for i, c := range components {
		if !c.ok {
			return nil, 0, false, false
		}
		if i == 0 || c.observedAt > observedAt {
			observedAt = c.observedAt
		}
		gapped = gapped || c.gapped
	}

	// Normalize the interpolated quaternion.
	qx, qy, qz, qw := components[3].value, components[4].value, components[5].value, components[6].value
	norm := math.Sqrt(qx*qx + qy*qy + qz*qz + qw*qw)
	if norm == 0 {
		qw, norm = 1, 1
	}
	tr := &s4wave_scene.Transform{
		Position: &s4wave_scene.Vec3{
			X: components[0].value,
			Y: components[1].value,
			Z: components[2].value,
		},
		Orientation: &s4wave_scene.Quat{
			X: qx / norm,
			Y: qy / norm,
			Z: qz / norm,
			W: qw / norm,
		},
		Scale: 1,
	}
	return tr, observedAt, gapped, true
}
