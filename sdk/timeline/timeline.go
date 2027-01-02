// Package s4wave_timeline defines the spacewave/timeline World object, its
// SMPTE timebase, segments, typed tracks, 3D motion curves, safety bounds,
// beat markers, and atomic World operations.
package s4wave_timeline

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
)

// nsPerSecond is the number of nanoseconds in one second.
const nsPerSecond uint64 = 1_000_000_000

// NewTimelineBlock constructs an empty Timeline block.
func NewTimelineBlock() block.Block {
	return &Timeline{}
}

// UnmarshalTimeline unmarshals a Timeline from a block cursor.
func UnmarshalTimeline(ctx context.Context, bcs *block.Cursor) (*Timeline, error) {
	return block.UnmarshalBlock[Timeline](ctx, bcs)
}

// WorldTitle returns the Timeline display name for object browsers.
func (t *Timeline) WorldTitle() string {
	return t.GetName()
}

// Validate checks the Timeline name, SMPTE timebase, unique segments, unique
// typed tracks, optional safety bounds, and optional beat markers.
func (t *Timeline) Validate() error {
	// Require a non-empty name and a valid SMPTE timebase.
	if len(t.GetName()) == 0 {
		return errors.New("timeline name is empty")
	}
	if err := t.GetTimebase().Validate(); err != nil {
		return err
	}

	// Validate each segment and require unique segment IDs.
	segIDs := make(map[string]struct{}, len(t.GetSegments()))
	for _, seg := range t.GetSegments() {
		if err := seg.Validate(); err != nil {
			return err
		}
		if _, dup := segIDs[seg.GetId()]; dup {
			return errors.Errorf("timeline segment %q: duplicate id", seg.GetId())
		}
		segIDs[seg.GetId()] = struct{}{}
	}

	// Validate each track and require unique track IDs.
	trackIDs := make(map[string]struct{}, len(t.GetTracks()))
	for _, trk := range t.GetTracks() {
		if err := trk.Validate(); err != nil {
			return err
		}
		if _, dup := trackIDs[trk.GetId()]; dup {
			return errors.Errorf("timeline track %q: duplicate id", trk.GetId())
		}
		trackIDs[trk.GetId()] = struct{}{}
	}

	// Validate optional safety bounds and beat markers when present.
	if bounds := t.GetSafetyBounds(); bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return err
		}
	}
	for _, bm := range t.GetBeatMarkers() {
		if err := bm.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// PutSegment inserts seg or replaces the existing segment with the same id in
// place so the order of other segments is preserved.
func (t *Timeline) PutSegment(seg *Segment) {
	for i, existing := range t.GetSegments() {
		if existing.GetId() == seg.GetId() {
			t.Segments[i] = seg
			return
		}
	}
	t.Segments = append(t.Segments, seg)
}

// DeleteSegment removes the segment with segmentID and returns whether it
// existed.
func (t *Timeline) DeleteSegment(segmentID string) bool {
	for i, existing := range t.GetSegments() {
		if existing.GetId() == segmentID {
			t.Segments = append(t.Segments[:i], t.Segments[i+1:]...)
			return true
		}
	}
	return false
}

// PutTrack inserts trk or replaces the existing track with the same id in
// place.
func (t *Timeline) PutTrack(trk *Track) {
	for i, existing := range t.GetTracks() {
		if existing.GetId() == trk.GetId() {
			t.Tracks[i] = trk
			return
		}
	}
	t.Tracks = append(t.Tracks, trk)
}

// DeleteTrack removes the track with trackID and returns whether it existed.
func (t *Timeline) DeleteTrack(trackID string) bool {
	for i, existing := range t.GetTracks() {
		if existing.GetId() == trackID {
			t.Tracks = append(t.Tracks[:i], t.Tracks[i+1:]...)
			return true
		}
	}
	return false
}

// PutClip inserts clip into the track identified by trackID or replaces an
// existing clip with the same id, verifying the clip matches the track's kind.
func (t *Timeline) PutClip(trackID string, clip *Clip) error {
	// Locate the target track by ID.
	var target *Track
	for _, trk := range t.GetTracks() {
		if trk.GetId() == trackID {
			target = trk
			break
		}
	}
	if target == nil {
		return errors.Errorf("timeline track %q not found", trackID)
	}

	// Verify the clip is valid for the track's kind, then insert or replace it.
	if err := clip.ValidateForTrackKind(target.GetKind()); err != nil {
		return err
	}
	for i, existing := range target.GetClips() {
		if existing.GetId() == clip.GetId() {
			target.Clips[i] = clip
			return nil
		}
	}
	target.Clips = append(target.Clips, clip)
	return nil
}

// DeleteClip removes the clip with clipID from trackID.
func (t *Timeline) DeleteClip(trackID, clipID string) error {
	// Locate the target track by ID.
	var target *Track
	for _, trk := range t.GetTracks() {
		if trk.GetId() == trackID {
			target = trk
			break
		}
	}
	if target == nil {
		return errors.Errorf("timeline track %q not found", trackID)
	}

	// Remove the matching clip from the track.
	for i, existing := range target.GetClips() {
		if existing.GetId() == clipID {
			target.Clips = append(target.Clips[:i], target.Clips[i+1:]...)
			return nil
		}
	}
	return errors.Errorf("timeline clip %q not found on track %q", clipID, trackID)
}

// Validate checks that the SMPTE timebase has positive numerator and
// denominator, and that drop-frame is used only with compatible 29.97/59.94
// rates.
func (tb *SmpteTimebase) Validate() error {
	// Require positive rational frame rate components.
	if tb.SizeVT() == 0 {
		return errors.New("smpte timebase is empty")
	}
	if tb.GetFpsNum() == 0 || tb.GetFpsDen() == 0 {
		return errors.New("smpte timebase fps_num and fps_den must be positive")
	}

	// Require standard NTSC 1001 denominator when drop-frame counting is set.
	if tb.GetDropFrame() {
		validDF := tb.GetFpsDen() == 1001 && (tb.GetFpsNum() == 30000 || tb.GetFpsNum() == 60000)
		if !validDF {
			return errors.Errorf("drop-frame timecode requires 30000/1001 or 60000/1001, got %d/%d", tb.GetFpsNum(), tb.GetFpsDen())
		}
	}
	return nil
}

// FrameDurationNs returns the truncated duration of one frame in nanoseconds.
func (tb *SmpteTimebase) FrameDurationNs() uint64 {
	if tb.GetFpsNum() == 0 || tb.GetFpsDen() == 0 {
		return 0
	}
	return (nsPerSecond * uint64(tb.GetFpsDen())) / uint64(tb.GetFpsNum())
}

// FormatTimecode formats timelineNs as an SMPTE HH:MM:SS:FF (or HH:MM:SS;FF
// for drop-frame) string using the timebase.
func (tb *SmpteTimebase) FormatTimecode(timelineNs uint64) string {
	// Guard against an uninitialized timebase.
	if tb.GetFpsNum() == 0 || tb.GetFpsDen() == 0 {
		return "00:00:00:00"
	}

	// Convert nanoseconds to whole frames using nominal integer FPS.
	nominalFPS := (uint64(tb.GetFpsNum()) + uint64(tb.GetFpsDen())/2) / uint64(tb.GetFpsDen())
	if nominalFPS == 0 {
		nominalFPS = 1
	}
	totalNs := timelineNs + tb.GetEpochNs()
	totalFrames := (totalNs / nsPerSecond) * nominalFPS
	remNs := totalNs % nsPerSecond
	totalFrames += (remNs * uint64(tb.GetFpsNum())) / (nsPerSecond * uint64(tb.GetFpsDen()))

	// Apply standard SMPTE drop-frame adjustment for 29.97/59.94 drop-frame.
	sep := ":"
	if tb.GetDropFrame() {
		sep = ";"
		dropPerMin := uint64(2)
		if nominalFPS == 60 {
			dropPerMin = 4
		}
		framesPer10Min := nominalFPS*600 - dropPerMin*9
		framesPerMin := nominalFPS*60 - dropPerMin
		tenMins := totalFrames / framesPer10Min
		rem := totalFrames % framesPer10Min
		extraDrops := uint64(0)
		if rem >= dropPerMin {
			extraDrops = ((rem - dropPerMin) / framesPerMin) * dropPerMin
		}
		totalFrames += tenMins*9*dropPerMin + extraDrops
	}

	// Split total frames into hours, minutes, seconds, and frames.
	ff := totalFrames % nominalFPS
	totalSecs := totalFrames / nominalFPS
	ss := totalSecs % 60
	totalMins := totalSecs / 60
	mm := totalMins % 60
	hh := totalMins / 60
	return fmt.Sprintf("%02d:%02d:%02d%s%02d", hh, mm, ss, sep, ff)
}

// Validate checks that the Segment has an id, positive duration, and a known
// gate mode.
func (s *Segment) Validate() error {
	// Require a non-empty segment with an id and positive duration.
	if s.SizeVT() == 0 {
		return errors.New("segment is empty")
	}
	if len(s.GetId()) == 0 {
		return errors.New("segment id is empty")
	}
	if s.GetDurationNs() == 0 {
		return errors.Errorf("segment %q: duration must be positive", s.GetId())
	}
	if err := validateSpan(s.GetStartNs(), s.GetDurationNs()); err != nil {
		return errors.Wrapf(err, "segment %q", s.GetId())
	}

	// Require a known non-zero gate mode.
	if _, ok := SegmentGateMode_name[int32(s.GetGateMode())]; !ok || s.GetGateMode() == SegmentGateMode_SEGMENT_GATE_MODE_UNKNOWN {
		return errors.Errorf("segment %q: unknown gate mode %v", s.GetId(), s.GetGateMode())
	}

	// Validate condition_gate presence and fields against the selected gate mode.
	cg := s.GetConditionGate()
	if s.GetGateMode() == SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
		if cg.SizeVT() == 0 {
			return errors.Errorf("segment %q: condition_gate is required for WAIT_CONDITION", s.GetId())
		}
		if strings.TrimSpace(cg.GetPortName()) == "" {
			return errors.Errorf("segment %q: condition_gate port_name is empty", s.GetId())
		}
		if cg.GetMaxAgeNs() <= 0 {
			return errors.Errorf("segment %q: condition_gate max_age_ns must be positive", s.GetId())
		}
	} else if cg.SizeVT() != 0 {
		return errors.Errorf("segment %q: condition_gate requires WAIT_CONDITION gate mode", s.GetId())
	}
	return nil
}

// Validate checks that the Track has an id, known kind, and valid clips whose
// bodies match the track kind under unique clip IDs.
func (t *Track) Validate() error {
	// Require a non-empty track id and a known track kind.
	if t.SizeVT() == 0 {
		return errors.New("track is empty")
	}
	if len(t.GetId()) == 0 {
		return errors.New("track id is empty")
	}
	if _, ok := TrackKind_name[int32(t.GetKind())]; !ok || t.GetKind() == TrackKind_TRACK_KIND_UNKNOWN {
		return errors.Errorf("track %q: unknown kind %v", t.GetId(), t.GetKind())
	}

	// Validate every clip against the track kind and check clip ID uniqueness.
	clipIDs := make(map[string]struct{}, len(t.GetClips()))
	for _, clip := range t.GetClips() {
		if err := clip.ValidateForTrackKind(t.GetKind()); err != nil {
			return errors.Wrapf(err, "track %q", t.GetId())
		}
		if _, dup := clipIDs[clip.GetId()]; dup {
			return errors.Errorf("track %q: duplicate clip id %q", t.GetId(), clip.GetId())
		}
		clipIDs[clip.GetId()] = struct{}{}
	}

	// Validate the optional linked recording reference.
	return validateRecordingRef(t.GetRecordingRef())
}

// validateRecordingRef ensures a TrackRecordingRef names a source, uses a
// non-negative gap threshold, and orders samples by non-decreasing offset_ns.
func validateRecordingRef(ref *TrackRecordingRef) error {
	// Allow tracks with no linked recording.
	if ref == nil || ref.SizeVT() == 0 {
		return nil
	}

	// Require a non-empty source key and non-negative gap threshold.
	if strings.TrimSpace(ref.GetSourceKey()) == "" {
		return errors.New("track recording source_key is empty")
	}
	if ref.GetMaxGapNs() < 0 {
		return errors.Errorf("track recording %q: max_gap_ns must be non-negative", ref.GetSourceKey())
	}

	// Require sample offsets to be monotonically non-decreasing.
	var prev int64
	for i, sample := range ref.GetSamples() {
		if i > 0 && sample.GetOffsetNs() < prev {
			return errors.Errorf("track recording %q: samples out of order at index %d", ref.GetSourceKey(), i)
		}
		prev = sample.GetOffsetNs()
	}
	return nil
}

// ValidateForTrackKind checks that the clip has an id, a valid body matching
// kind, and valid internal fields.
func (c *Clip) ValidateForTrackKind(kind TrackKind) error {
	// Require a non-empty clip id.
	if c.SizeVT() == 0 {
		return errors.New("clip is empty")
	}
	if len(c.GetId()) == 0 {
		return errors.New("clip id is empty")
	}
	if err := validateSpan(c.GetStartNs(), c.GetDurationNs()); err != nil {
		return errors.Wrapf(err, "clip %q", c.GetId())
	}

	// Match the clip body variant against the enclosing track kind.
	switch kind {
	case TrackKind_TRACK_KIND_AUDIO:
		audio := c.GetAudio()
		if audio.SizeVT() == 0 {
			return errors.Errorf("clip %q: audio track requires audio clip body", c.GetId())
		}
		return audio.Validate()
	case TrackKind_TRACK_KIND_CONTROL:
		ctrl := c.GetControl()
		if ctrl.SizeVT() == 0 {
			return errors.Errorf("clip %q: control track requires control clip body", c.GetId())
		}
		return ctrl.Validate()
	case TrackKind_TRACK_KIND_SIGNAL:
		sig := c.GetSignal()
		if sig.SizeVT() == 0 {
			return errors.Errorf("clip %q: signal track requires signal clip body", c.GetId())
		}
		return sig.Validate()
	case TrackKind_TRACK_KIND_SPATIAL:
		sp := c.GetSpatial()
		if sp.SizeVT() == 0 {
			return errors.Errorf("clip %q: spatial track requires spatial clip body", c.GetId())
		}
		return sp.Validate()
	default:
		return errors.Errorf("clip %q: unsupported track kind %v", c.GetId(), kind)
	}
}

// Validate checks that the AudioClip references a UnixFS object and path with
// a finite gain.
func (a *AudioClip) Validate() error {
	if len(a.GetObjectKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "audio clip")
	}
	if len(a.GetPath()) == 0 {
		return errors.New("audio clip path is empty")
	}
	if math.IsNaN(a.GetGainDb()) || math.IsInf(a.GetGainDb(), 0) {
		return errors.New("audio clip gain_db is not finite")
	}
	return nil
}

// Validate checks that the ControlClip has a channel, an optional valid raw
// lane, and non-decreasing finite keyframes within the lane's value range.
func (c *ControlClip) Validate() error {
	// Require a non-empty control channel name.
	if len(c.GetChannel()) == 0 {
		return errors.New("control clip channel is empty")
	}

	// Validate the optional raw device-native lane.
	lane := c.GetLane()
	if lane != nil {
		if err := lane.Validate(); err != nil {
			return errors.Wrapf(err, "control clip %q", c.GetChannel())
		}
	}

	// Require monotonically non-decreasing offsets and finite scalar values,
	// normalized to [0, 1] on DMX and MIDI lanes.
	normalized := lane.Normalized()
	var prev uint64
	for i, kf := range c.GetKeyframes() {
		if i > 0 && kf.GetOffsetNs() < prev {
			return errors.Errorf("control clip %q: keyframes out of order at index %d", c.GetChannel(), i)
		}
		prev = kf.GetOffsetNs()
		if math.IsNaN(kf.GetValue()) || math.IsInf(kf.GetValue(), 0) {
			return errors.Errorf("control clip %q: keyframe %d value is not finite", c.GetChannel(), i)
		}
		if normalized && (kf.GetValue() < 0 || kf.GetValue() > 1) {
			return errors.Errorf("control clip %q: keyframe %d value %v outside [0, 1]", c.GetChannel(), i, kf.GetValue())
		}
		if err := validateInterpolation(kf.GetInterpolation()); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks that the SignalClip names a non-empty cue id.
func (s *SignalClip) Validate() error {
	if len(s.GetCueId()) == 0 {
		return errors.New("signal clip cue_id is empty")
	}
	return nil
}

// Validate checks that the SpatialClip names a target frame and carries a
// valid 3D motion curve.
func (s *SpatialClip) Validate() error {
	if len(s.GetFrameKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "spatial clip frame")
	}
	return s.GetCurve().Validate()
}

// Validate checks that the MotionCurve3D has at least one keyframe in
// non-decreasing offset order with valid 3D transforms and finite tangents.
func (m *MotionCurve3D) Validate() error {
	// Require at least one keyframe.
	if m.SizeVT() == 0 || len(m.GetKeyframes()) == 0 {
		return errors.New("motion curve has no keyframes")
	}

	// Validate each keyframe's ordering, transform, interpolation, and tangents.
	var prev uint64
	for i, kf := range m.GetKeyframes() {
		if i > 0 && kf.GetOffsetNs() < prev {
			return errors.Errorf("motion curve keyframes out of order at index %d", i)
		}
		prev = kf.GetOffsetNs()
		if err := kf.GetTransform().Validate(); err != nil {
			return errors.Wrapf(err, "motion curve keyframe %d", i)
		}
		if err := validateInterpolation(kf.GetInterpolation()); err != nil {
			return errors.Wrapf(err, "motion curve keyframe %d", i)
		}
		if err := validateFiniteVec3(kf.GetTangentIn()); err != nil {
			return errors.Wrapf(err, "motion curve keyframe %d tangent_in", i)
		}
		if err := validateFiniteVec3(kf.GetTangentOut()); err != nil {
			return errors.Wrapf(err, "motion curve keyframe %d tangent_out", i)
		}
	}
	return nil
}

// Validate checks that SafetyBounds has finite, ordered min/max coordinates
// when set, and non-negative finite speed/acceleration limits.
func (b *SafetyBounds) Validate() error {
	// Check workspace AABB coordinates when min or max is provided.
	minP, maxP := b.GetMinPosition(), b.GetMaxPosition()
	if err := validateFiniteVec3(minP); err != nil {
		return errors.Wrap(err, "safety bounds min_position")
	}
	if err := validateFiniteVec3(maxP); err != nil {
		return errors.Wrap(err, "safety bounds max_position")
	}
	if minP != nil && maxP != nil {
		if minP.GetX() > maxP.GetX() || minP.GetY() > maxP.GetY() || minP.GetZ() > maxP.GetZ() {
			return errors.New("safety bounds min_position exceeds max_position")
		}
	}

	// Check that all kinematic limits are finite and non-negative.
	for name, val := range map[string]float64{
		"max_linear_speed_mps":    b.GetMaxLinearSpeedMps(),
		"max_angular_speed_radps": b.GetMaxAngularSpeedRadps(),
		"max_linear_accel_mps2":   b.GetMaxLinearAccelMps2(),
	} {
		if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
			return errors.Errorf("safety bounds %s must be finite and non-negative", name)
		}
	}
	return nil
}

// ContainsPosition reports whether pos lies inside the SafetyBounds AABB. Any
// position passes while the box lacks a corner. A corner at the origin is set:
// it encodes to zero bytes, so only a nil corner is unset.
func (b *SafetyBounds) ContainsPosition(pos *s4wave_scene.Vec3) bool {
	// Allow any position when a box corner is unset.
	minP, maxP := b.GetMinPosition(), b.GetMaxPosition()
	if minP == nil || maxP == nil {
		return true
	}

	// Check pos against the configured 3D AABB.
	x, y, z := pos.GetX(), pos.GetY(), pos.GetZ()
	return x >= minP.GetX() && x <= maxP.GetX() &&
		y >= minP.GetY() && y <= maxP.GetY() &&
		z >= minP.GetZ() && z <= maxP.GetZ()
}

// Validate checks that BeatMarker has positive bar/beat and positive finite
// BPM.
func (m *BeatMarker) Validate() error {
	if m.SizeVT() == 0 {
		return errors.New("beat marker is empty")
	}
	if m.GetBar() == 0 || m.GetBeat() == 0 {
		return errors.New("beat marker bar and beat must be >= 1")
	}
	if bpm := m.GetBpm(); math.IsNaN(bpm) || math.IsInf(bpm, 0) || bpm <= 0 {
		return errors.Errorf("beat marker bpm %v must be finite and positive", bpm)
	}
	return nil
}

// validateSpan checks that a span ends within the signed nanosecond clock the
// runner schedules on, so its end neither wraps nor lands before its start.
func validateSpan(startNs, durationNs uint64) error {
	if startNs > math.MaxInt64 || durationNs > math.MaxInt64-startNs {
		return errors.Errorf("start %d plus duration %d exceeds the timeline clock", startNs, durationNs)
	}
	return nil
}

// validateInterpolation checks that interp is a known CurveInterpolation value
// (or unset, which defaults to linear).
func validateInterpolation(interp CurveInterpolation) error {
	if _, ok := CurveInterpolation_name[int32(interp)]; !ok {
		return errors.Errorf("unknown curve interpolation %v", interp)
	}
	return nil
}

// validateFiniteVec3 ensures every component of v is finite when v is set.
func validateFiniteVec3(v *s4wave_scene.Vec3) error {
	if v.SizeVT() == 0 {
		return nil
	}
	for _, c := range []float64{v.GetX(), v.GetY(), v.GetZ()} {
		if math.IsNaN(c) || math.IsInf(c, 0) {
			return errors.New("vector component is not finite")
		}
	}
	return nil
}

// _ is a type assertion.
var (
	_ block.Block       = (*Timeline)(nil)
	_ world.TitledBlock = (*Timeline)(nil)
)
