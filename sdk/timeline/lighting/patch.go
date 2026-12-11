package s4wave_timeline_lighting

import (
	"math"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// ResolvedProfile returns the patch's profile, or DefaultFixtureProfile when
// unset.
func (f *FixturePatch) ResolvedProfile() *FixtureProfile {
	if p := f.GetProfile(); p.SizeVT() != 0 {
		return p
	}
	return DefaultFixtureProfile()
}

// Validate checks the fixture's frame, track, DMX placement, profile, color,
// and intensity.
func (f *FixturePatch) Validate() error {
	// Require the fixture frame and the followed track.
	if f.GetFrameKey() == "" {
		return errors.New("fixture frame_key is empty")
	}
	if f.GetTrackId() == "" {
		return errors.Errorf("fixture %q: track_id is empty", f.GetFrameKey())
	}

	// Require the fixture to fit inside one sACN universe.
	prof := f.ResolvedProfile()
	if err := prof.Validate(); err != nil {
		return errors.Wrapf(err, "fixture %q", f.GetFrameKey())
	}
	lane := &s4wave_timeline.DmxLane{Universe: f.GetUniverse(), Address: f.GetAddress()}
	if err := lane.Validate(); err != nil {
		return errors.Wrapf(err, "fixture %q", f.GetFrameKey())
	}
	if end := int(f.GetAddress()) + prof.Footprint() - 1; end > s4wave_timeline.DMXUniverseSize {
		return errors.Errorf("fixture %q: slots %d-%d exceed the universe", f.GetFrameKey(), f.GetAddress(), end)
	}

	// Check the optional color and intensity.
	if err := f.GetColor().Validate(); err != nil {
		return errors.Wrapf(err, "fixture %q", f.GetFrameKey())
	}
	if v := f.GetIntensity(); math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		return errors.Errorf("fixture %q: intensity must be within [0, 1]", f.GetFrameKey())
	}
	return nil
}

// Validate checks every fixture in the patch.
func (p *Patch) Validate() error {
	for i, f := range p.GetFixtures() {
		if err := f.Validate(); err != nil {
			return errors.Wrapf(err, "patch fixture %d", i)
		}
	}
	return nil
}
