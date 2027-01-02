package s4wave_timeline

import "math"

// RecordingComparison aligns a Track's linked recording samples onto the
// timeline clock, splits missing-data gaps into separate contiguous segments,
// and summarizes the maximum difference against the simulated track curve.
type RecordingComparison struct {
	// SourceKey identifies the recording source.
	SourceKey string
	// Label is the display label for the recording overlay.
	Label string
	// Channel is the optional control channel filter applied during comparison.
	Channel string
	// Segments holds the contiguous runs of present aligned samples.
	Segments []RecordingSegment
	// GapCount counts how many gaps split the recording into separate segments.
	GapCount int
	// HasMaxDiff reports whether at least one present sample overlapped a
	// simulated track value.
	HasMaxDiff bool
	// MaxDiff is the largest absolute difference between Recorded and Simulated.
	MaxDiff float64
	// MaxDiffOffsetNs is the timeline clock offset where MaxDiff occurred.
	MaxDiffOffsetNs int64
	// MaxDiffRecorded is the recorded value where MaxDiff occurred.
	MaxDiffRecorded float64
	// MaxDiffSimulated is the simulated value where MaxDiff occurred.
	MaxDiffSimulated float64
}

// CompareTrackRecording aligns track's recording samples onto the timeline
// clock using clock_offset_ns, splits gaps on present=false or gaps exceeding
// max_gap_ns without interpolating across them, and computes the maximum
// absolute difference against EvaluateControlTrack on the same clock.
func CompareTrackRecording(track *Track) *RecordingComparison {
	// Return nil when the track has no recording reference attached.
	if track == nil || track.GetRecordingRef().SizeVT() == 0 {
		return nil
	}
	ref := track.GetRecordingRef()
	comp := &RecordingComparison{
		SourceKey: ref.GetSourceKey(),
		Label:     ref.GetLabel(),
		Channel:   ref.GetChannel(),
	}

	// Walk samples in order, splitting segments at explicit or distance gaps.
	var current []RecordingPoint
	var prevT int64
	flush := func() {
		if len(current) == 0 {
			return
		}
		comp.Segments = append(comp.Segments, RecordingSegment{Points: current})
		current = nil
	}
	for _, sample := range ref.GetSamples() {
		// Align the sample timestamp onto the single timeline clock.
		t := sample.GetOffsetNs() + ref.GetClockOffsetNs()
		if !sample.GetPresent() {
			if len(current) > 0 {
				flush()
				comp.GapCount++
			}
			continue
		}
		if len(current) > 0 && ref.GetMaxGapNs() > 0 && t-prevT > ref.GetMaxGapNs() {
			flush()
			comp.GapCount++
		}

		// Evaluate the simulated track at the same timeline clock offset.
		pt := RecordingPoint{
			OffsetNs: t,
			Recorded: sample.GetValue(),
		}
		if sim, ok := evaluateControlSampleAt(track, t, ref.GetChannel()); ok {
			pt.Simulated = sim
			pt.HasSimulated = true
			pt.Diff = math.Abs(pt.Recorded - sim)
			if !comp.HasMaxDiff || pt.Diff > comp.MaxDiff {
				comp.HasMaxDiff = true
				comp.MaxDiff = pt.Diff
				comp.MaxDiffOffsetNs = t
				comp.MaxDiffRecorded = pt.Recorded
				comp.MaxDiffSimulated = sim
			}
		}

		// Append the aligned sample and advance the previous present timestamp.
		current = append(current, pt)
		prevT = t
	}

	// Flush the final contiguous segment, if any.
	flush()
	return comp
}

// evaluateControlSampleAt evaluates track at timelineNs on the timeline clock,
// returning the first sample matching channel (or the first sample when channel
// is empty). Negative offsets return false.
func evaluateControlSampleAt(track *Track, timelineNs int64, channel string) (float64, bool) {
	// Reject negative aligned offsets and tracks that evaluate no control clip.
	if timelineNs < 0 || track.GetMuted() || track.GetKind() != TrackKind_TRACK_KIND_CONTROL {
		return 0, false
	}

	// Return the first clip on the channel that covers the offset.
	for _, clip := range track.GetClips() {
		if channel != "" && clip.GetControl().GetChannel() != channel {
			continue
		}
		if val, ok := evaluateControlClipAt(clip, uint64(timelineNs)); ok {
			return val, true
		}
	}
	return 0, false
}

// EvaluateRecordingAt evaluates track's linked recording at timelineNs on the
// single timeline clock without interpolating across missing samples. When
// timelineNs lands on an explicit missing sample, inside a gap exceeding
// max_gap_ns, or outside recorded coverage, InGap is true and HasRecorded is
// false while preserving the last real observation before timelineNs.
func EvaluateRecordingAt(track *Track, timelineNs int64) *RecordingSampleAt {
	// Return nil when the track carries no recording reference.
	if track == nil || track.GetRecordingRef().SizeVT() == 0 {
		return nil
	}
	ref := track.GetRecordingRef()
	out := &RecordingSampleAt{
		SourceKey: ref.GetSourceKey(),
		Label:     ref.GetLabel(),
		Channel:   ref.GetChannel(),
		OffsetNs:  timelineNs,
		InGap:     true,
	}
	if sim, ok := evaluateControlSampleAt(track, timelineNs, ref.GetChannel()); ok {
		out.HasSimulated = true
		out.Simulated = sim
	}

	// Scan aligned samples to find an exact sample, covering real segment, or gap.
	var (
		havePrev   bool
		prevT      int64
		prevVal    float64
		gapAfter   bool
		maxGap     = ref.GetMaxGapNs()
		clockShift = ref.GetClockOffsetNs()
	)
	for _, sample := range ref.GetSamples() {
		t := sample.GetOffsetNs() + clockShift
		if !sample.GetPresent() {
			if t < timelineNs {
				gapAfter = true
				continue
			}
			break
		}
		if t == timelineNs {
			out.InGap = false
			out.HasRecorded = true
			out.ExactMatch = true
			out.SampleOffsetNs = t
			out.Recorded = sample.GetValue()
			return out
		}
		if t < timelineNs {
			havePrev = true
			prevT = t
			prevVal = sample.GetValue()
			gapAfter = false
			continue
		}

		// First present sample after timelineNs: cover only if contiguous with prev.
		if havePrev && !gapAfter && (maxGap <= 0 || t-prevT <= maxGap) {
			out.InGap = false
			out.HasRecorded = true
			out.ExactMatch = false
			out.SampleOffsetNs = prevT
			out.Recorded = prevVal
			return out
		}
		break
	}

	// Preserve the last real observation prior to timelineNs when in an explicit gap.
	if havePrev {
		out.HasLastObserved = true
		out.LastObservedOffsetNs = prevT
		out.LastRecorded = prevVal
	}
	return out
}
