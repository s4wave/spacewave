package s4wave_posetrack

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
)

// validateRawControlBytes rejects raw ASCII control bytes before any trimming.
func validateRawControlBytes(field, raw string) error {
	for i := range len(raw) {
		b := raw[i]
		if b < 0x20 || b == 0x7f {
			return errors.Errorf("%s contains control byte 0x%02x", field, b)
		}
	}
	return nil
}

// CompareAtInReference builds a PoseComparison for frameKey expressed in
// referenceFrameKey by composing parentToRef onto cloned observation and
// estimate transforms without mutating caller inputs.
func CompareAtInReference(
	frameKey string,
	referenceFrameKey string,
	parentToRef *s4wave_scene.Transform,
	pinnedAt time.Time,
	observations []*Pose,
	estimates []*PoseEstimate,
	staleAfter time.Duration,
) (*PoseComparison, error) {
	// Validate frame and reference keys against empty or control-byte values.
	if len(frameKey) == 0 {
		return nil, errors.New("frame key is empty")
	}
	if err := validateRawControlBytes("frame key", frameKey); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("reference frame key", referenceFrameKey); err != nil {
		return nil, err
	}

	// Clone and map raw observations into referenceFrameKey without mutating inputs.
	mappedObs := make([]*Pose, 0, len(observations))
	for _, obs := range observations {
		if obs == nil || (obs.GetFrameKey() != "" && obs.GetFrameKey() != frameKey) {
			continue
		}
		if err := validateRawControlBytes("observation source", obs.GetSource()); err != nil {
			return nil, err
		}
		if err := validateRawControlBytes("observation calibration rev", obs.GetCalibrationRev()); err != nil {
			return nil, err
		}
		cloned := obs.CloneVT()
		if parentToRef.SizeVT() != 0 && cloned.GetTransform().SizeVT() != 0 {
			cloned.Transform = parentToRef.Compose(cloned.GetTransform())
		}
		mappedObs = append(mappedObs, cloned)
	}

	// Clone and map separate estimates into referenceFrameKey without mutating inputs.
	mappedEst := make([]*PoseEstimate, 0, len(estimates))
	for _, est := range estimates {
		if est == nil || (est.GetFrameKey() != "" && est.GetFrameKey() != frameKey) {
			continue
		}
		if err := validateRawControlBytes("estimate source", est.GetSource()); err != nil {
			return nil, err
		}
		if err := validateRawControlBytes("estimate rule", est.GetRule()); err != nil {
			return nil, err
		}
		for _, in := range est.GetInputs() {
			if err := validateRawControlBytes("estimate input source", in.GetSource()); err != nil {
				return nil, err
			}
			if err := validateRawControlBytes("estimate input calibration rev", in.GetCalibrationRev()); err != nil {
				return nil, err
			}
		}
		cloned := est.CloneVT()
		if parentToRef.SizeVT() != 0 && cloned.GetTransform().SizeVT() != 0 {
			cloned.Transform = parentToRef.Compose(cloned.GetTransform())
		}
		mappedEst = append(mappedEst, cloned)
	}

	// Build the comparison and stamp the reference frame key.
	comparison := CompareAt(frameKey, pinnedAt, mappedObs, mappedEst, staleAfter)
	comparison.ReferenceFrameKey = referenceFrameKey
	return comparison, nil
}

// CompareAt builds a PoseComparison for frameKey at pinnedAt from the raw
// source observations and separate estimates. Observations older than
// staleAfter (when staleAfter > 0) are marked OBSERVATION_STATUS_STALE with
// their last reliable position and age preserved.
func CompareAt(
	frameKey string,
	pinnedAt time.Time,
	observations []*Pose,
	estimates []*PoseEstimate,
	staleAfter time.Duration,
) *PoseComparison {
	// Deduplicate observations per source keeping the newest capture time.
	latestObs := make(map[string]*Pose, len(observations))
	for _, obs := range observations {
		if obs == nil || (obs.GetFrameKey() != "" && obs.GetFrameKey() != frameKey) {
			continue
		}
		prev := latestObs[obs.GetSource()]
		if prev != nil && obs.GetCapturedAt().AsTime().Before(prev.GetCapturedAt().AsTime()) {
			continue
		}
		latestObs[obs.GetSource()] = obs
	}

	// Evaluate each raw observation against pinnedAt in sorted source order.
	pinnedMs := pinnedAt.UnixMilli()
	obsList := make([]*ComparedObservation, 0, len(latestObs))
	missingBySource := make(map[string]bool, len(latestObs))
	anyMissingCal := false
	for _, obs := range latestObs {
		co := buildComparedObservation(obs, pinnedMs, staleAfter)
		obsList = append(obsList, co)
		missingBySource[co.GetSource()] = co.GetMissingCalibration()
		if co.GetMissingCalibration() {
			anyMissingCal = true
		}
	}
	slices.SortFunc(obsList, func(a, b *ComparedObservation) int {
		return cmp.Compare(a.GetSource(), b.GetSource())
	})

	// Deduplicate separate estimates per source keeping the newest capture time.
	latestEst := make(map[string]*PoseEstimate, len(estimates))
	for _, est := range estimates {
		if est == nil || (est.GetFrameKey() != "" && est.GetFrameKey() != frameKey) {
			continue
		}
		prev := latestEst[est.GetSource()]
		if prev != nil && est.GetCapturedAt().AsTime().Before(prev.GetCapturedAt().AsTime()) {
			continue
		}
		latestEst[est.GetSource()] = est
	}

	// Evaluate each separate estimate and flag missing calibration on any input.
	estList := make([]*ComparedEstimate, 0, len(latestEst))
	for _, est := range latestEst {
		ce := buildComparedEstimate(est, pinnedMs, staleAfter, missingBySource)
		estList = append(estList, ce)
		if ce.GetMissingCalibration() {
			anyMissingCal = true
		}
	}
	slices.SortFunc(estList, func(a, b *ComparedEstimate) int {
		return cmp.Compare(a.GetSource(), b.GetSource())
	})

	// Compute pairwise Euclidean distances between raw observations with positions.
	disagreements := make([]*SourceDisagreement, 0)
	for i := range len(obsList) {
		a := obsList[i]
		if a.GetTransform().SizeVT() == 0 {
			continue
		}
		for j := i + 1; j < len(obsList); j++ {
			b := obsList[j]
			if b.GetTransform().SizeVT() == 0 {
				continue
			}
			var missing []string
			if a.GetMissingCalibration() {
				missing = append(missing, a.GetSource())
			}
			if b.GetMissingCalibration() {
				missing = append(missing, b.GetSource())
			}
			disagreements = append(disagreements, &SourceDisagreement{
				SourceA:                   a.GetSource(),
				SourceB:                   b.GetSource(),
				DistanceMeters:            positionDistance(a.GetTransform().GetPosition(), b.GetTransform().GetPosition()),
				MissingCalibration:        len(missing) != 0,
				MissingCalibrationSources: missing,
			})
		}
	}

	return &PoseComparison{
		FrameKey:           frameKey,
		PinnedAt:           timestamppb.New(pinnedAt),
		Observations:       obsList,
		Estimates:          estList,
		Disagreements:      disagreements,
		MissingCalibration: anyMissingCal,
	}
}

// buildComparedObservation projects one raw Pose into a ComparedObservation at
// pinnedMs.
func buildComparedObservation(obs *Pose, pinnedMs int64, staleAfter time.Duration) *ComparedObservation {
	// Determine age and freshness status relative to pinnedMs.
	cal := obs.GetCalibrationRev()
	co := &ComparedObservation{
		Source:             obs.GetSource(),
		Transform:          obs.GetTransform().CloneVT(),
		ObservedAt:         obs.GetCapturedAt().CloneVT(),
		CalibrationRev:     cal,
		MissingCalibration: cal == "",
		Status:             ObservationStatus_OBSERVATION_STATUS_ABSENT,
	}
	if obs.Confidence != nil {
		co.Confidence = new(*obs.Confidence)
	}
	if obs.GetTransform().SizeVT() == 0 || obs.GetCapturedAt().SizeVT() == 0 {
		return co
	}

	// Compute age from the capture time and mark readings past staleAfter stale.
	ageMs := pinnedMs - obs.GetCapturedAt().AsTime().UnixMilli()
	co.AgeMs = ageMs
	co.Status = ObservationStatus_OBSERVATION_STATUS_OBSERVED
	if staleAfter > 0 && ageMs > staleAfter.Milliseconds() {
		co.Status = ObservationStatus_OBSERVATION_STATUS_STALE
	}
	return co
}

// buildComparedEstimate projects one separate PoseEstimate into a
// ComparedEstimate at pinnedMs, flagging missing calibration on any input.
func buildComparedEstimate(
	est *PoseEstimate,
	pinnedMs int64,
	staleAfter time.Duration,
	missingBySource map[string]bool,
) *ComparedEstimate {
	// Copy estimate metadata and linked inputs while checking calibration presence.
	inputs := make([]*PoseEstimateInput, 0, len(est.GetInputs()))
	missingCal := false
	for _, in := range est.GetInputs() {
		inputs = append(inputs, in.CloneVT())
		if in.GetCalibrationRev() == "" || missingBySource[in.GetSource()] {
			missingCal = true
		}
	}
	ce := &ComparedEstimate{
		Source:             est.GetSource(),
		Transform:          est.GetTransform().CloneVT(),
		ObservedAt:         est.GetCapturedAt().CloneVT(),
		Rule:               est.GetRule(),
		Inputs:             inputs,
		FlowgraphKey:       est.GetFlowgraphKey(),
		NodeId:             est.GetNodeId(),
		MissingCalibration: missingCal,
		Status:             ObservationStatus_OBSERVATION_STATUS_ABSENT,
	}
	if est.Confidence != nil {
		ce.Confidence = new(*est.Confidence)
	}
	if est.GetTransform().SizeVT() == 0 || est.GetCapturedAt().SizeVT() == 0 {
		return ce
	}

	// Compute age from the estimate time and mark estimates past staleAfter stale.
	ageMs := pinnedMs - est.GetCapturedAt().AsTime().UnixMilli()
	ce.AgeMs = ageMs
	ce.Status = ObservationStatus_OBSERVATION_STATUS_OBSERVED
	if staleAfter > 0 && ageMs > staleAfter.Milliseconds() {
		ce.Status = ObservationStatus_OBSERVATION_STATUS_STALE
	}
	return ce
}

// positionDistance returns the Euclidean distance in meters between a and b.
func positionDistance(a, b *s4wave_scene.Vec3) float64 {
	dx := a.GetX() - b.GetX()
	dy := a.GetY() - b.GetY()
	dz := a.GetZ() - b.GetZ()
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// FormatAge formats an age in milliseconds concisely, matching the Scene
// viewer and text readout.
func FormatAge(ageMs int64) string {
	abs := ageMs
	if abs < 0 {
		abs = -abs
	}
	if abs < 1000 {
		return strconv.FormatInt(ageMs, 10) + " ms"
	}
	return strconv.FormatFloat(float64(ageMs)/1000, 'f', 1, 64) + " s"
}

// FormatComparison renders c as a deterministic multi-line text readout
// showing the frame, pinned time, sources, positions, ages, confidence,
// calibration status, pairwise distances apart and separate estimates.
func FormatComparison(c *PoseComparison) string {
	// Write header with frame key, optional reference frame, pinned time and units.
	var b strings.Builder
	b.WriteString("Frame: ")
	b.WriteString(c.GetFrameKey())
	b.WriteByte('\n')
	if ref := c.GetReferenceFrameKey(); ref != "" {
		b.WriteString("Reference frame: ")
		b.WriteString(ref)
		b.WriteByte('\n')
	}
	b.WriteString("Pinned at: ")
	if c.GetPinnedAt().SizeVT() != 0 {
		b.WriteString(c.GetPinnedAt().AsTime().UTC().Format("2006-01-02T15:04:05.000Z"))
	} else {
		b.WriteString("unset")
	}
	b.WriteString(" (units: m)\n")

	// Surface missing calibration up front across both raw observations and estimate inputs.
	var uncalibrated []string
	for _, obs := range c.GetObservations() {
		if obs.GetMissingCalibration() {
			uncalibrated = append(uncalibrated, sourceLabel(obs.GetSource()))
		}
	}
	for _, est := range c.GetEstimates() {
		for _, in := range est.GetInputs() {
			if in.GetCalibrationRev() == "" {
				uncalibrated = append(uncalibrated, sourceLabel(in.GetSource()))
			}
		}
	}
	slices.Sort(uncalibrated)
	uncalibrated = slices.Compact(uncalibrated)
	if len(uncalibrated) != 0 {
		b.WriteString("Warning: missing calibration on ")
		b.WriteString(strings.Join(uncalibrated, ", "))
		b.WriteByte('\n')
	} else if c.GetMissingCalibration() {
		b.WriteString("Warning: missing calibration\n")
	}

	// Write raw observations with position, age, confidence, calibration and status.
	b.WriteString("Observations (")
	b.WriteString(strconv.Itoa(len(c.GetObservations())))
	b.WriteString("):\n")
	for _, obs := range c.GetObservations() {
		b.WriteString("  - ")
		b.WriteString(sourceLabel(obs.GetSource()))
		b.WriteString(": ")
		writeTransformPosition(&b, obs.GetTransform())
		b.WriteString(" | age ")
		b.WriteString(FormatAge(obs.GetAgeMs()))
		b.WriteString(" | confidence ")
		writeConfidence(&b, obs.Confidence)
		b.WriteString(" | calibration ")
		if obs.GetMissingCalibration() {
			b.WriteString("missing")
		} else {
			b.WriteString(obs.GetCalibrationRev())
		}
		b.WriteString(" | ")
		b.WriteString(statusLabel(obs.GetStatus()))
		b.WriteByte('\n')
	}

	// Write pairwise distances apart between raw sources.
	b.WriteString("Distances apart (")
	b.WriteString(strconv.Itoa(len(c.GetDisagreements())))
	b.WriteString("):\n")
	for _, d := range c.GetDisagreements() {
		b.WriteString("  - ")
		b.WriteString(sourceLabel(d.GetSourceA()))
		b.WriteString(" <-> ")
		b.WriteString(sourceLabel(d.GetSourceB()))
		b.WriteString(": ")
		b.WriteString(strconv.FormatFloat(d.GetDistanceMeters(), 'f', 3, 64))
		b.WriteString(" m")
		if d.GetMissingCalibration() {
			labels := make([]string, 0, len(d.GetMissingCalibrationSources()))
			for _, src := range d.GetMissingCalibrationSources() {
				labels = append(labels, sourceLabel(src))
			}
			b.WriteString(" (uncalibrated: ")
			b.WriteString(strings.Join(labels, ", "))
			b.WriteByte(')')
		}
		b.WriteByte('\n')
	}

	// Write separate estimates and their linked inputs.
	b.WriteString("Estimates (")
	b.WriteString(strconv.Itoa(len(c.GetEstimates())))
	b.WriteString("):\n")
	for _, est := range c.GetEstimates() {
		b.WriteString("  - ")
		b.WriteString(sourceLabel(est.GetSource()))
		if est.GetRule() != "" {
			b.WriteString(" [")
			b.WriteString(est.GetRule())
			b.WriteByte(']')
		}
		b.WriteString(": ")
		writeTransformPosition(&b, est.GetTransform())
		b.WriteString(" | age ")
		b.WriteString(FormatAge(est.GetAgeMs()))
		b.WriteString(" | confidence ")
		writeConfidence(&b, est.Confidence)
		b.WriteString(" | inputs: ")
		if len(est.GetInputs()) == 0 {
			b.WriteString("none")
		} else {
			names := make([]string, 0, len(est.GetInputs()))
			for _, in := range est.GetInputs() {
				names = append(names, sourceLabel(in.GetSource()))
			}
			b.WriteString(strings.Join(names, ", "))
		}
		if est.GetMissingCalibration() {
			b.WriteString(" | missing input calibration")
		}
		b.WriteString(" | ")
		b.WriteString(statusLabel(est.GetStatus()))
		b.WriteByte('\n')
	}
	return b.String()
}

// sourceLabel returns source or "(default)" when empty.
func sourceLabel(source string) string {
	if source == "" {
		return "(default)"
	}
	return source
}

// writeTransformPosition formats a transform's position in meters.
func writeTransformPosition(b *strings.Builder, tr *s4wave_scene.Transform) {
	// Report an unknown position when no transform was recorded.
	if tr.SizeVT() == 0 {
		b.WriteString("pos unknown")
		return
	}

	// Format the x, y, z coordinates in meters.
	p := tr.GetPosition()
	coords := []string{
		strconv.FormatFloat(p.GetX(), 'f', 3, 64),
		strconv.FormatFloat(p.GetY(), 'f', 3, 64),
		strconv.FormatFloat(p.GetZ(), 'f', 3, 64),
	}
	b.WriteString("pos (")
	b.WriteString(strings.Join(coords, ", "))
	b.WriteString(") m")
}

// writeConfidence formats an optional confidence value, distinguishing absent
// confidence from zero.
func writeConfidence(b *strings.Builder, confidence *float64) {
	if confidence == nil {
		b.WriteString("none")
		return
	}
	b.WriteString(strconv.FormatFloat(*confidence, 'f', 2, 64))
}

// statusLabel formats an ObservationStatus for text readouts.
func statusLabel(status ObservationStatus) string {
	switch status {
	case ObservationStatus_OBSERVATION_STATUS_OBSERVED:
		return "observed"
	case ObservationStatus_OBSERVATION_STATUS_STALE:
		return "stale"
	case ObservationStatus_OBSERVATION_STATUS_ABSENT:
		return "absent"
	default:
		return "unknown"
	}
}
