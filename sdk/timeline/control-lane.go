package s4wave_timeline

import (
	"math"
	"sort"
	"strings"

	"github.com/pkg/errors"
)

const (
	// MaxDMXUniverse is the highest sACN (E1.31) universe number.
	MaxDMXUniverse = 63999
	// DMXUniverseSize is the number of slots in one DMX512 universe.
	DMXUniverseSize = 512
)

// ControlSample is one evaluated control clip value at a timeline position.
type ControlSample struct {
	// ClipID is the evaluated clip's ID.
	ClipID string
	// Channel is the clip's abstract control channel name.
	Channel string
	// Lane is the clip's raw device-native lane, or nil for an abstract curve.
	Lane *ControlLane
	// Value is the evaluated curve value.
	Value float64
}

// Validate checks that the ControlLane selects exactly one valid target.
func (l *ControlLane) Validate() error {
	switch t := l.GetTarget().(type) {
	case *ControlLane_Dmx:
		return t.Dmx.Validate()
	case *ControlLane_Midi:
		return t.Midi.Validate()
	case *ControlLane_Osc:
		return t.Osc.Validate()
	default:
		return errors.New("control lane target is empty")
	}
}

// Normalized reports whether the lane scales curve values from [0, 1] to its
// device resolution, as DMX and MIDI lanes do.
func (l *ControlLane) Normalized() bool {
	return l.GetDmx() != nil || l.GetMidi() != nil
}

// Validate checks that the DmxLane addresses a slot inside one sACN universe.
func (d *DmxLane) Validate() error {
	// Require an sACN universe number in range.
	if d.GetUniverse() == 0 || d.GetUniverse() > MaxDMXUniverse {
		return errors.Errorf("dmx lane universe %d out of range 1-%d", d.GetUniverse(), MaxDMXUniverse)
	}

	// Require the coarse slot, and the fine slot after it when set, inside the
	// universe.
	last := uint32(DMXUniverseSize)
	if d.GetFine() {
		last--
	}
	if d.GetAddress() == 0 || d.GetAddress() > last {
		return errors.Errorf("dmx lane address %d out of range 1-%d", d.GetAddress(), DMXUniverseSize)
	}
	return nil
}

// Validate checks that the MidiLane names a channel, message kind, and 7-bit
// number.
func (m *MidiLane) Validate() error {
	// Require a 1-based MIDI channel.
	if m.GetChannel() == 0 || m.GetChannel() > 16 {
		return errors.Errorf("midi lane channel %d out of range 1-16", m.GetChannel())
	}

	// Require a known message kind and a 7-bit controller or note number.
	if _, ok := MidiMessageKind_name[int32(m.GetKind())]; !ok || m.GetKind() == MidiMessageKind_MIDI_MESSAGE_KIND_UNKNOWN {
		return errors.Errorf("midi lane: unknown message kind %v", m.GetKind())
	}
	if m.GetNumber() > 127 {
		return errors.Errorf("midi lane number %d out of range 0-127", m.GetNumber())
	}
	return nil
}

// Validate checks that the OscLane has a well-formed OSC address and a known
// argument type.
func (o *OscLane) Validate() error {
	// Require an address pattern that starts with a slash and has no characters
	// OSC 1.0 reserves.
	addr := o.GetAddress()
	if !strings.HasPrefix(addr, "/") {
		return errors.Errorf("osc lane address %q must start with /", addr)
	}
	if strings.ContainsAny(addr, " #,\x00") {
		return errors.Errorf("osc lane address %q contains a reserved character", addr)
	}

	// Require a known argument type.
	if _, ok := OscArgType_name[int32(o.GetArgType())]; !ok {
		return errors.Errorf("osc lane: unknown argument type %v", o.GetArgType())
	}
	return nil
}

// Evaluate returns the curve value at offsetNs from the clip start. It holds
// the first and last keyframe values outside their range and returns false
// when the clip has no keyframes. Scalar keyframes carry no tangents, so cubic
// Bezier segments ease in and out with flat tangents.
func (c *ControlClip) Evaluate(offsetNs uint64) (float64, bool) {
	// Hold the end keyframes outside the keyed range.
	kfs := c.GetKeyframes()
	if len(kfs) == 0 {
		return 0, false
	}
	if offsetNs <= kfs[0].GetOffsetNs() {
		return kfs[0].GetValue(), true
	}
	last := kfs[len(kfs)-1]
	if offsetNs >= last.GetOffsetNs() {
		return last.GetValue(), true
	}

	// Find the bracketing keyframe pair: k1 is the first keyframe after offsetNs.
	next := sort.Search(len(kfs), func(i int) bool { return kfs[i].GetOffsetNs() > offsetNs })
	k0, k1 := kfs[next-1], kfs[next]

	// Interpolate according to the leaving keyframe's mode.
	u := float64(offsetNs-k0.GetOffsetNs()) / float64(k1.GetOffsetNs()-k0.GetOffsetNs())
	v0, v1 := k0.GetValue(), k1.GetValue()
	switch k0.GetInterpolation() {
	case CurveInterpolation_CURVE_INTERPOLATION_STEP:
		return v0, true
	case CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER:
		u = u * u * (3 - 2*u)
	}
	return v0 + (v1-v0)*u, true
}

// EvaluateControlTrack evaluates every control clip on trk that covers timeNs
// and returns one sample per clip in clip order. Muted and non-control tracks
// return nil.
func EvaluateControlTrack(trk *Track, timeNs uint64) []ControlSample {
	// Skip muted and non-control tracks.
	if trk.GetMuted() || trk.GetKind() != TrackKind_TRACK_KIND_CONTROL {
		return nil
	}

	// Evaluate each control clip whose span covers timeNs.
	var out []ControlSample
	for _, clip := range trk.GetClips() {
		val, ok := evaluateControlClipAt(clip, timeNs)
		if !ok {
			continue
		}
		ctrl := clip.GetControl()
		out = append(out, ControlSample{
			ClipID:  clip.GetId(),
			Channel: ctrl.GetChannel(),
			Lane:    ctrl.GetLane(),
			Value:   val,
		})
	}
	return out
}

// evaluateControlClipAt returns clip's curve value at timeNs. It returns false
// for another clip kind, outside the clip's span, and without keyframes.
func evaluateControlClipAt(clip *Clip, timeNs uint64) (float64, bool) {
	ctrl, start := clip.GetControl(), clip.GetStartNs()
	if ctrl == nil || timeNs < start || timeNs-start > clip.GetDurationNs() {
		return 0, false
	}
	return ctrl.Evaluate(timeNs - start)
}

// Validate checks that every ColorRGB component is finite and in [0, 1].
func (c *ColorRGB) Validate() error {
	for _, v := range []float64{c.GetR(), c.GetG(), c.GetB()} {
		if math.IsNaN(v) || v < 0 || v > 1 {
			return errors.New("color component must be in [0, 1]")
		}
	}
	return nil
}
