package s4wave_timeline_safety

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// DefaultSampleStepNs is the default static verification sampling step (50 ms).
const DefaultSampleStepNs uint64 = 50_000_000

// kinematicEpsilon avoids false positives from floating-point rounding at exact
// boundary limits.
const kinematicEpsilon = 1e-6

// ErrSafetyVerificationFailed is wrapped by VerificationError when static
// SafetyBounds verification rejects a Timeline.
var ErrSafetyVerificationFailed = errors.New("timeline safety bounds verification failed")

// ViolationKind identifies the category of a static or runtime safety breach.
type ViolationKind string

const (
	// ViolationKindInvalidBounds indicates malformed SafetyBounds configuration.
	ViolationKindInvalidBounds ViolationKind = "invalid_bounds"
	// ViolationKindGeofence indicates an agent leaves the 3D keep-in AABB.
	ViolationKindGeofence ViolationKind = "geofence"
	// ViolationKindHumanKeepOut indicates an agent enters a human keep-out radius.
	ViolationKindHumanKeepOut ViolationKind = "human_keep_out"
	// ViolationKindSeparation indicates two agents violate minimum separation.
	ViolationKindSeparation ViolationKind = "separation"
	// ViolationKindLinearSpeed indicates an agent exceeds max linear speed.
	ViolationKindLinearSpeed ViolationKind = "linear_speed"
	// ViolationKindAngularSpeed indicates an agent exceeds max angular speed.
	ViolationKindAngularSpeed ViolationKind = "angular_speed"
	// ViolationKindLinearAccel indicates an agent exceeds max linear acceleration.
	ViolationKindLinearAccel ViolationKind = "linear_accel"
)

// Violation describes one actionable SafetyBounds breach at a specific time
// and position.
type Violation struct {
	// Kind classifies the safety rule that failed.
	Kind ViolationKind
	// TimeNs is the timeline timestamp in nanoseconds where the violation occurs.
	TimeNs uint64
	// TrackID is the primary spatial track ID involved.
	TrackID string
	// OtherTrackID is the second spatial track ID for inter-agent separation.
	OtherTrackID string
	// HumanID is the keep-out zone identifier for human keep-out breaches.
	HumanID string
	// ClipID is the clip ID on TrackID covering TimeNs.
	ClipID string
	// Position is the offending 3D position in meters.
	Position Vec3
	// Measured is the observed value (distance, speed, accel, or coordinate).
	Measured float64
	// Limit is the violated bound (minimum distance or maximum kinematic cap).
	Limit float64
	// Message is a human-readable, actionable description of the violation.
	Message string
}

// VerificationReport summarizes the outcome of static SafetyBounds verification.
type VerificationReport struct {
	// Passed is true when zero violations were found.
	Passed bool
	// SamplesChecked is the number of timeline timestamps evaluated.
	SamplesChecked int
	// TracksChecked is the number of active spatial tracks inspected.
	TracksChecked int
	// Violations lists the worst-case violations recorded per offending entity.
	Violations []Violation
}

// HasKind reports whether the report contains at least one violation of kind.
func (r *VerificationReport) HasKind(kind ViolationKind) bool {
	if r == nil {
		return false
	}
	for _, v := range r.Violations {
		if v.Kind == kind {
			return true
		}
	}
	return false
}

// Summary formats a concise human-readable summary of the verification report.
func (r *VerificationReport) Summary() string {
	// Handle nil or passing reports cleanly.
	if r == nil || r.Passed {
		return "safety verification passed"
	}

	// Join up to the first five violation messages for readability.
	limit := len(r.Violations)
	if limit > 5 {
		limit = 5
	}
	parts := make([]string, 0, limit)
	for i := range limit {
		parts = append(parts, r.Violations[i].Message)
	}
	if len(r.Violations) > limit {
		parts = append(parts, fmt.Sprintf("... and %d more", len(r.Violations)-limit))
	}
	return fmt.Sprintf("safety verification failed (%d violation(s)): %s", len(r.Violations), strings.Join(parts, "; "))
}

// Err returns nil when verification passed, or a typed *VerificationError
// carrying this report when verification failed.
func (r *VerificationReport) Err() error {
	if r == nil || r.Passed {
		return nil
	}
	return &VerificationError{Report: r}
}

// VerificationError is returned when static SafetyBounds verification rejects
// a Timeline or arming transition.
type VerificationError struct {
	// Report holds the structured list of safety violations.
	Report *VerificationReport
}

// Error returns the formatted summary of safety violations.
func (e *VerificationError) Error() string {
	return e.Report.Summary()
}

// Unwrap allows errors.Is(err, ErrSafetyVerificationFailed) to match.
func (e *VerificationError) Unwrap() error {
	return ErrSafetyVerificationFailed
}

// HumanKeepOut defines a static or dynamic human keep-out sphere that agents
// must stay outside of during timeline execution.
type HumanKeepOut struct {
	// ID uniquely identifies this human or keep-out zone in violation reports.
	ID string
	// RadiusM is the minimum clearance radius in meters. Zero falls back to
	// VerifyOptions.HumanKeepOutRadiusM.
	RadiusM float64
	// Position is the static 3D position when Trajectory and PositionAt are nil.
	Position *s4wave_scene.Vec3
	// Trajectory optionally describes a moving human along a 3D motion curve.
	Trajectory *s4wave_timeline.MotionCurve3D
	// StartNs is the start timestamp for Trajectory.
	StartNs uint64
	// DurationNs is the active duration for Trajectory. Zero means always active.
	DurationNs uint64
	// PositionAt optionally computes a dynamic human position at timeNs.
	PositionAt func(timeNs uint64) (Vec3, bool)
}

// positionAt evaluates the human keep-out center at timeNs.
func (h HumanKeepOut) positionAt(timeNs uint64) (Vec3, bool) {
	// Prefer an explicit callback when supplied.
	if h.PositionAt != nil {
		return h.PositionAt(timeNs)
	}

	// Evaluate a dynamic MotionCurve3D trajectory when present.
	if h.Trajectory.SizeVT() != 0 {
		if timeNs < h.StartNs {
			return Vec3{}, false
		}
		offset := timeNs - h.StartNs
		if h.DurationNs > 0 && offset > h.DurationNs {
			return Vec3{}, false
		}
		pos, _, ok := EvaluateCurve(h.Trajectory, offset)
		return pos, ok
	}

	// Fall back to a static 3D position.
	if h.Position.SizeVT() != 0 {
		return Vec3FromProto(h.Position), true
	}
	return Vec3{}, false
}

// VerifyOptions configures additional static safety checks beyond the
// Timeline's embedded SafetyBounds proto.
type VerifyOptions struct {
	// BoundsOverride optionally replaces tl.GetSafetyBounds() during verification.
	BoundsOverride *s4wave_timeline.SafetyBounds
	// MinSeparationM enforces a minimum Euclidean distance in meters between any
	// two active spatial tracks. Zero disables inter-agent separation checks.
	MinSeparationM float64
	// HumanKeepOutRadiusM is the default keep-out radius in meters for entries
	// in HumanKeepOuts whose own RadiusM is zero.
	HumanKeepOutRadiusM float64
	// HumanKeepOuts lists static or dynamic human keep-out zones to enforce.
	HumanKeepOuts []HumanKeepOut
	// SampleStepNs sets the curve sampling interval in nanoseconds. Zero uses
	// DefaultSampleStepNs (50 ms).
	SampleStepNs uint64
}

// violationKey deduplicates repeated samples of the same violation category
// for one track/pair, retaining the worst exceedance.
type violationKey struct {
	kind   ViolationKind
	trackA string
	trackB string
}

// trackKinematicState stores the previous sample and velocity of one track for
// finite-difference speed and acceleration checks.
type trackKinematicState struct {
	hasPrev    bool
	prevTimeNs uint64
	prevPos    Vec3
	prevOrient Quat
	hasPrevVel bool
	prevVel    Vec3
}

// VerifyTimeline statically verifies all active spatial tracks in tl against
// SafetyBounds (3D keep-in geofence, linear/angular speed, linear acceleration),
// dynamic human keep-out radii, and minimum inter-agent separation.
func VerifyTimeline(tl *s4wave_timeline.Timeline, opts VerifyOptions) *VerificationReport {
	// Resolve bounds and reject malformed SafetyBounds or negative policy limits.
	report := &VerificationReport{Passed: true}
	bounds := opts.BoundsOverride
	if bounds.SizeVT() == 0 && tl.SizeVT() != 0 {
		bounds = tl.GetSafetyBounds()
	}
	if err := validateVerifyInputs(bounds, opts); err != nil {
		report.Passed = false
		report.Violations = append(report.Violations, Violation{
			Kind:    ViolationKindInvalidBounds,
			Message: err.Error(),
		})
		return report
	}

	// Collect active spatial tracks and build the sorted evaluation timeline.
	tracks := activeSpatialTracks(tl)
	report.TracksChecked = len(tracks)
	if len(tracks) == 0 {
		return report
	}
	times := buildSampleTimestamps(tracks, opts.SampleStepNs)
	report.SamplesChecked = len(times)

	// Sweep all sample timestamps and retain the worst violation per entity.
	worst := make(map[violationKey]Violation)
	kinematics := make([]trackKinematicState, len(tracks))
	active := make([]evaluatedTrackSample, 0, len(tracks))
	for _, t := range times {
		active = active[:0]
		for i, trk := range tracks {
			sample, ok := EvaluateTrack(trk, t)
			if !ok {
				kinematics[i].hasPrev = false
				kinematics[i].hasPrevVel = false
				continue
			}
			active = append(active, evaluatedTrackSample{trackID: trk.GetId(), sample: sample})
			checkGeofence(worst, trk.GetId(), t, sample, bounds)
			checkHumanKeepOuts(worst, trk.GetId(), t, sample, opts)
			checkKinematics(worst, trk.GetId(), t, sample, bounds, &kinematics[i])
		}
		if opts.MinSeparationM > 0 && len(active) > 1 {
			checkInterAgentSeparation(worst, t, active, opts.MinSeparationM)
		}
	}

	// Finalize deterministic sorted violations list.
	if len(worst) > 0 {
		report.Passed = false
		report.Violations = sortedViolations(worst)
	}
	return report
}

// evaluatedTrackSample pairs a track ID with its evaluated 3D pose at one time.
type evaluatedTrackSample struct {
	trackID string
	sample  PoseSample
}

// validateVerifyInputs validates SafetyBounds and VerifyOptions numeric fields.
func validateVerifyInputs(bounds *s4wave_timeline.SafetyBounds, opts VerifyOptions) error {
	// Validate SafetyBounds when configured.
	if bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return err
		}
	}

	// Validate separation and human keep-out radii are finite and non-negative.
	if math.IsNaN(opts.MinSeparationM) || math.IsInf(opts.MinSeparationM, 0) || opts.MinSeparationM < 0 {
		return errors.Errorf("min_separation_m %v must be finite and non-negative", opts.MinSeparationM)
	}
	if math.IsNaN(opts.HumanKeepOutRadiusM) || math.IsInf(opts.HumanKeepOutRadiusM, 0) || opts.HumanKeepOutRadiusM < 0 {
		return errors.Errorf("human_keep_out_radius_m %v must be finite and non-negative", opts.HumanKeepOutRadiusM)
	}
	for i, h := range opts.HumanKeepOuts {
		if math.IsNaN(h.RadiusM) || math.IsInf(h.RadiusM, 0) || h.RadiusM < 0 {
			return errors.Errorf("human keep-out %d (%q) radius %v must be finite and non-negative", i, h.ID, h.RadiusM)
		}
	}
	return nil
}

// activeSpatialTracks extracts non-muted TRACK_KIND_SPATIAL tracks from tl.
func activeSpatialTracks(tl *s4wave_timeline.Timeline) []*s4wave_timeline.Track {
	// Return early when the timeline is empty.
	if tl.SizeVT() == 0 {
		return nil
	}

	// Collect all unmuted spatial tracks carrying at least one clip.
	var out []*s4wave_timeline.Track
	for _, trk := range tl.GetTracks() {
		if trk.GetMuted() || trk.GetKind() != s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
			continue
		}
		if len(trk.GetClips()) == 0 {
			continue
		}
		out = append(out, trk)
	}
	return out
}

// buildSampleTimestamps constructs the sorted, deduplicated union of uniform
// grid samples, clip boundaries, and exact keyframe timestamps across tracks.
func buildSampleTimestamps(tracks []*s4wave_timeline.Track, stepNs uint64) []uint64 {
	// Determine the sampling step and overall [minStart, maxEnd] span.
	if stepNs == 0 {
		stepNs = DefaultSampleStepNs
	}
	var times []uint64
	var minStart uint64 = math.MaxUint64
	var maxEnd uint64
	for _, trk := range tracks {
		for _, clip := range trk.GetClips() {
			start := clip.GetStartNs()
			end := start + clip.GetDurationNs()
			if start < minStart {
				minStart = start
			}
			if end > maxEnd {
				maxEnd = end
			}
			times = append(times, start, end)
			for _, kf := range clip.GetSpatial().GetCurve().GetKeyframes() {
				kt := start + kf.GetOffsetNs()
				if kt <= end {
					times = append(times, kt)
				}
			}
		}
	}

	// Add uniform grid samples across [minStart, maxEnd] to catch curve overshoot.
	if minStart <= maxEnd {
		for t := minStart; t <= maxEnd; {
			times = append(times, t)
			if maxEnd-t < stepNs {
				break
			}
			t += stepNs
		}
	}

	// Sort and deduplicate all timestamps.
	slices.Sort(times)
	return slices.Compact(times)
}

// checkGeofence checks whether sample.Position lies inside the 3D keep-in AABB.
func checkGeofence(worst map[violationKey]Violation, trackID string, timeNs uint64, sample PoseSample, bounds *s4wave_timeline.SafetyBounds) {
	// Skip geofence check when no AABB is configured.
	if bounds.SizeVT() == 0 {
		return
	}
	minP, maxP := bounds.GetMinPosition(), bounds.GetMaxPosition()
	if minP.SizeVT() == 0 || maxP.SizeVT() == 0 {
		return
	}

	// Measure the largest out-of-bounds excursion along X, Y, or Z.
	p := sample.Position
	axis := ""
	var measured, limit, excursion float64
	checkAxis := func(name string, val, lo, hi float64) {
		// Compare against the lower and upper bounds on this axis.
		if val < lo-kinematicEpsilon && (lo-val) > excursion {
			excursion = lo - val
			axis, measured, limit = name+"<min", val, lo
		}
		if val > hi+kinematicEpsilon && (val-hi) > excursion {
			excursion = val - hi
			axis, measured, limit = name+">max", val, hi
		}
	}

	// Evaluate all three axes and return early when inside the AABB.
	checkAxis("x", p.X, minP.GetX(), maxP.GetX())
	checkAxis("y", p.Y, minP.GetY(), maxP.GetY())
	checkAxis("z", p.Z, minP.GetZ(), maxP.GetZ())
	if excursion == 0 {
		return
	}

	// Record the worst geofence excursion for this track.
	v := Violation{
		Kind:     ViolationKindGeofence,
		TimeNs:   timeNs,
		TrackID:  trackID,
		ClipID:   sample.ClipID,
		Position: p,
		Measured: measured,
		Limit:    limit,
		Message: fmt.Sprintf(
			"geofence violation on track %q at %dns (%s): %.3fm outside limit %.3fm at (%.2f, %.2f, %.2f)",
			trackID, timeNs, axis, measured, limit, p.X, p.Y, p.Z,
		),
	}
	recordWorstUpper(worst, violationKey{kind: ViolationKindGeofence, trackA: trackID}, v, excursion)
}

// checkHumanKeepOuts verifies clearance from all active dynamic human zones.
func checkHumanKeepOuts(worst map[violationKey]Violation, trackID string, timeNs uint64, sample PoseSample, opts VerifyOptions) {
	for i, h := range opts.HumanKeepOuts {
		radius := h.RadiusM
		if radius == 0 {
			radius = opts.HumanKeepOutRadiusM
		}
		if radius <= 0 {
			continue
		}
		hPos, ok := h.positionAt(timeNs)
		if !ok {
			continue
		}
		dist := sample.Position.Distance(hPos)
		if dist+kinematicEpsilon >= radius {
			continue
		}
		humanID := h.ID
		if humanID == "" {
			humanID = fmt.Sprintf("human-%d", i+1)
		}
		v := Violation{
			Kind:     ViolationKindHumanKeepOut,
			TimeNs:   timeNs,
			TrackID:  trackID,
			HumanID:  humanID,
			ClipID:   sample.ClipID,
			Position: sample.Position,
			Measured: dist,
			Limit:    radius,
			Message: fmt.Sprintf(
				"human keep-out violation on track %q near %q at %dns: distance %.3fm < required %.3fm",
				trackID, humanID, timeNs, dist, radius,
			),
		}
		recordWorstLower(worst, violationKey{kind: ViolationKindHumanKeepOut, trackA: trackID, trackB: humanID}, v)
	}
}

// checkKinematics verifies linear speed, angular speed, and linear acceleration
// against SafetyBounds using consecutive samples on one track.
func checkKinematics(
	worst map[violationKey]Violation,
	trackID string,
	timeNs uint64,
	sample PoseSample,
	bounds *s4wave_timeline.SafetyBounds,
	st *trackKinematicState,
) {
	// Initialize state on the first active sample of a clip run.
	if !st.hasPrev || timeNs <= st.prevTimeNs {
		st.hasPrev = true
		st.prevTimeNs = timeNs
		st.prevPos = sample.Position
		st.prevOrient = sample.Orientation
		st.hasPrevVel = false
		return
	}

	// Compute interval velocity and check linear and angular speed limits.
	dtSec := float64(timeNs-st.prevTimeNs) / 1e9
	vel := sample.Position.Sub(st.prevPos).Scale(1.0 / dtSec)
	speed := vel.Norm()
	if maxSpeed := bounds.GetMaxLinearSpeedMps(); maxSpeed > 0 && speed > maxSpeed+kinematicEpsilon {
		v := Violation{
			Kind:     ViolationKindLinearSpeed,
			TimeNs:   timeNs,
			TrackID:  trackID,
			ClipID:   sample.ClipID,
			Position: sample.Position,
			Measured: speed,
			Limit:    maxSpeed,
			Message: fmt.Sprintf(
				"linear speed violation on track %q at %dns: %.3fm/s > limit %.3fm/s",
				trackID, timeNs, speed, maxSpeed,
			),
		}
		recordWorstUpper(worst, violationKey{kind: ViolationKindLinearSpeed, trackA: trackID}, v, speed-maxSpeed)
	}
	if maxAng := bounds.GetMaxAngularSpeedRadps(); maxAng > 0 {
		angSpeed := AngularDistanceRad(st.prevOrient, sample.Orientation) / dtSec
		if angSpeed > maxAng+kinematicEpsilon {
			v := Violation{
				Kind:     ViolationKindAngularSpeed,
				TimeNs:   timeNs,
				TrackID:  trackID,
				ClipID:   sample.ClipID,
				Position: sample.Position,
				Measured: angSpeed,
				Limit:    maxAng,
				Message: fmt.Sprintf(
					"angular speed violation on track %q at %dns: %.3frad/s > limit %.3frad/s",
					trackID, timeNs, angSpeed, maxAng,
				),
			}
			recordWorstUpper(worst, violationKey{kind: ViolationKindAngularSpeed, trackA: trackID}, v, angSpeed-maxAng)
		}
	}

	// Check linear acceleration when a previous velocity sample exists.
	if st.hasPrevVel {
		accel := vel.Sub(st.prevVel).Norm() / dtSec
		if maxAccel := bounds.GetMaxLinearAccelMps2(); maxAccel > 0 && accel > maxAccel+kinematicEpsilon {
			v := Violation{
				Kind:     ViolationKindLinearAccel,
				TimeNs:   timeNs,
				TrackID:  trackID,
				ClipID:   sample.ClipID,
				Position: sample.Position,
				Measured: accel,
				Limit:    maxAccel,
				Message: fmt.Sprintf(
					"linear acceleration violation on track %q at %dns: %.3fm/s^2 > limit %.3fm/s^2",
					trackID, timeNs, accel, maxAccel,
				),
			}
			recordWorstUpper(worst, violationKey{kind: ViolationKindLinearAccel, trackA: trackID}, v, accel-maxAccel)
		}
	}

	// Advance kinematic state for the next sample.
	st.prevTimeNs = timeNs
	st.prevPos = sample.Position
	st.prevOrient = sample.Orientation
	st.prevVel = vel
	st.hasPrevVel = true
}

// checkInterAgentSeparation verifies pairwise Euclidean distance across all
// active spatial tracks at timeNs.
func checkInterAgentSeparation(worst map[violationKey]Violation, timeNs uint64, active []evaluatedTrackSample, minSep float64) {
	for i := 0; i < len(active); i++ {
		for j := i + 1; j < len(active); j++ {
			a, b := active[i], active[j]
			dist := a.sample.Position.Distance(b.sample.Position)
			if dist+kinematicEpsilon >= minSep {
				continue
			}
			ta, tb := a.trackID, b.trackID
			if ta > tb {
				ta, tb = tb, ta
			}
			v := Violation{
				Kind:         ViolationKindSeparation,
				TimeNs:       timeNs,
				TrackID:      ta,
				OtherTrackID: tb,
				ClipID:       a.sample.ClipID,
				Position:     a.sample.Position,
				Measured:     dist,
				Limit:        minSep,
				Message: fmt.Sprintf(
					"inter-agent separation violation between %q and %q at %dns: distance %.3fm < minimum %.3fm",
					ta, tb, timeNs, dist, minSep,
				),
			}
			recordWorstLower(worst, violationKey{kind: ViolationKindSeparation, trackA: ta, trackB: tb}, v)
		}
	}
}

// recordWorstUpper stores v if no prior violation exists for key or if v has a
// larger exceedance above its limit.
func recordWorstUpper(worst map[violationKey]Violation, key violationKey, v Violation, excursion float64) {
	prev, exists := worst[key]
	if !exists || excursion > math.Abs(prev.Measured-prev.Limit) {
		worst[key] = v
	}
}

// recordWorstLower stores v if no prior violation exists for key or if v has a
// smaller measured distance below its required minimum.
func recordWorstLower(worst map[violationKey]Violation, key violationKey, v Violation) {
	prev, exists := worst[key]
	if !exists || v.Measured < prev.Measured {
		worst[key] = v
	}
}

// sortedViolations returns the recorded violations in deterministic order by
// timestamp, kind, track ID, and secondary ID.
func sortedViolations(worst map[violationKey]Violation) []Violation {
	// Extract all map entries into a slice.
	out := make([]Violation, 0, len(worst))
	for _, v := range worst {
		out = append(out, v)
	}

	// Sort deterministically by TimeNs, Kind, TrackID, OtherTrackID, HumanID.
	slices.SortFunc(out, func(a, b Violation) int {
		// Compare timestamp, violation kind, and offending identifiers in order.
		if c := cmp.Compare(a.TimeNs, b.TimeNs); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if c := cmp.Compare(a.TrackID, b.TrackID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.OtherTrackID, b.OtherTrackID); c != 0 {
			return c
		}
		return cmp.Compare(a.HumanID, b.HumanID)
	})
	return out
}
