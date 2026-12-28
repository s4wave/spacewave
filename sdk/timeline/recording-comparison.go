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
	// Reject negative aligned offsets before converting to uint64.
	if timelineNs < 0 {
		return 0, false
	}
	samples := EvaluateControlTrack(track, uint64(timelineNs))
	for _, s := range samples {
		if channel == "" || s.Channel == channel {
			return s.Value, true
		}
	}
	return 0, false
}
