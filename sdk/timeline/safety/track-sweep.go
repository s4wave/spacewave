package s4wave_timeline_safety

import (
	"cmp"
	"slices"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// trackSweep evaluates one spatial track at ascending times. It gives the same
// samples as EvaluateTrack without visiting every clip at every time.
type trackSweep struct {
	trk *s4wave_timeline.Track
	// pending lists the clips with keyframes that have not started, by start.
	pending []int
	// active lists the started clips that have not ended, in track order.
	active []int
}

// newTrackSweep starts a sweep of trk before its first clip.
func newTrackSweep(trk *s4wave_timeline.Track) *trackSweep {
	// Collect the clips that can give a sample.
	clips := trk.GetClips()
	pending := make([]int, 0, len(clips))
	for i, clip := range clips {
		if len(clip.GetSpatial().GetCurve().GetKeyframes()) != 0 {
			pending = append(pending, i)
		}
	}

	// Order them by start, so the sweep admits each clip once.
	slices.SortStableFunc(pending, func(a, b int) int {
		return cmp.Compare(clips[a].GetStartNs(), clips[b].GetStartNs())
	})
	return &trackSweep{trk: trk, pending: pending}
}

// at returns the track's sample at timeNs, which must not be before the time of
// the previous call. The first clip in track order covering timeNs gives it.
func (s *trackSweep) at(timeNs uint64) (PoseSample, bool) {
	// Admit the clips that started, keeping the active clips in track order.
	clips := s.trk.GetClips()
	for len(s.pending) != 0 && clips[s.pending[0]].GetStartNs() <= timeNs {
		pos, _ := slices.BinarySearch(s.active, s.pending[0])
		s.active = slices.Insert(s.active, pos, s.pending[0])
		s.pending = s.pending[1:]
	}

	// Drop the clips that ended before timeNs.
	s.active = slices.DeleteFunc(s.active, func(i int) bool {
		return timeNs-clips[i].GetStartNs() > clips[i].GetDurationNs()
	})
	if len(s.active) == 0 {
		return PoseSample{}, false
	}

	// Evaluate the first covering clip.
	clip := clips[s.active[0]]
	pos, orient, ok := EvaluateCurve(clip.GetSpatial().GetCurve(), timeNs-clip.GetStartNs())
	return newPoseSample(s.trk, clip, pos, orient), ok
}
