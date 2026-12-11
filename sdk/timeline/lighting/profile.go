// Package s4wave_timeline_lighting implements the spatial-lighting Flowgraph
// node: a bridge that aims moving-head fixtures placed on SpatialFrames at
// Timeline spatial tracks, solves their pan, tilt, dimmer, and RGB attributes
// from each target and fixture pose, and emits the resulting DMX512 universes
// as sACN (E1.31) on an injectable transport.
package s4wave_timeline_lighting

import (
	"encoding/binary"
	"math"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// FixtureState is one fixture's solved attribute values.
type FixtureState struct {
	// PanDeg is the pan angle in degrees, positive turning left about +Y.
	PanDeg float64
	// TiltDeg is the tilt angle in degrees, positive raising the beam.
	TiltDeg float64
	// Dimmer is the intensity from 0 to 1.
	Dimmer float64
	// R is the red level from 0 to 1.
	R float64
	// G is the green level from 0 to 1.
	G float64
	// B is the blue level from 0 to 1.
	B float64
}

// DefaultFixtureProfile returns the 8-slot moving-head profile: 16-bit pan,
// 16-bit tilt, dimmer, red, green, and blue, with 540 degrees of pan and 270
// degrees of tilt.
func DefaultFixtureProfile() *FixtureProfile {
	return &FixtureProfile{
		PanRangeDeg:     540,
		TiltRangeDeg:    270,
		PanChannel:      1,
		PanFineChannel:  2,
		TiltChannel:     3,
		TiltFineChannel: 4,
		DimmerChannel:   5,
		RedChannel:      6,
		GreenChannel:    7,
		BlueChannel:     8,
	}
}

// Validate checks that the profile has positive finite ranges and in-range
// slot offsets.
func (p *FixtureProfile) Validate() error {
	// Require positive finite pan and tilt travel.
	for _, r := range []float64{p.GetPanRangeDeg(), p.GetTiltRangeDeg()} {
		if r <= 0 || math.IsInf(r, 0) || math.IsNaN(r) {
			return errors.New("fixture profile pan_range_deg and tilt_range_deg must be positive and finite")
		}
	}

	// Require every slot offset to fit in one universe.
	if fp := p.Footprint(); fp > s4wave_timeline.DMXUniverseSize {
		return errors.Errorf("fixture profile footprint %d exceeds %d slots", fp, s4wave_timeline.DMXUniverseSize)
	}
	return nil
}

// channels returns the profile's slot offsets in a fixed order.
func (p *FixtureProfile) channels() [8]uint32 {
	return [8]uint32{
		p.GetPanChannel(), p.GetPanFineChannel(),
		p.GetTiltChannel(), p.GetTiltFineChannel(),
		p.GetDimmerChannel(),
		p.GetRedChannel(), p.GetGreenChannel(), p.GetBlueChannel(),
	}
}

// Footprint returns the number of slots the fixture spans from its address.
func (p *FixtureProfile) Footprint() int {
	return int(max(0, slicesMax(p.channels())))
}

// Encode writes st into slots, where slots[0] is the fixture's start
// address. Pan and tilt map their centered range onto 16 bits split across
// the coarse and fine slots.
func (p *FixtureProfile) Encode(slots []byte, st FixtureState) {
	// Write pan and tilt as 16-bit positions.
	writeWide(slots, p.GetPanChannel(), p.GetPanFineChannel(), angleToUnit(st.PanDeg, p.GetPanRangeDeg()))
	writeWide(slots, p.GetTiltChannel(), p.GetTiltFineChannel(), angleToUnit(st.TiltDeg, p.GetTiltRangeDeg()))

	// Write the dimmer and color as 8-bit levels.
	writeSlot(slots, p.GetDimmerChannel(), unitByte(st.Dimmer))
	writeSlot(slots, p.GetRedChannel(), unitByte(st.R))
	writeSlot(slots, p.GetGreenChannel(), unitByte(st.G))
	writeSlot(slots, p.GetBlueChannel(), unitByte(st.B))
}

// Decode reads the fixture state from slots, where slots[0] is the fixture's
// start address. It inverts Encode up to DMX quantization.
func (p *FixtureProfile) Decode(slots []byte) FixtureState {
	return FixtureState{
		PanDeg:  unitToAngle(readWide(slots, p.GetPanChannel(), p.GetPanFineChannel()), p.GetPanRangeDeg()),
		TiltDeg: unitToAngle(readWide(slots, p.GetTiltChannel(), p.GetTiltFineChannel()), p.GetTiltRangeDeg()),
		Dimmer:  float64(readSlot(slots, p.GetDimmerChannel())) / 255,
		R:       float64(readSlot(slots, p.GetRedChannel())) / 255,
		G:       float64(readSlot(slots, p.GetGreenChannel())) / 255,
		B:       float64(readSlot(slots, p.GetBlueChannel())) / 255,
	}
}

// angleToUnit maps an angle centered in rangeDeg onto 0 to 1.
func angleToUnit(deg, rangeDeg float64) float64 {
	return clamp01((deg + rangeDeg/2) / rangeDeg)
}

// unitToAngle maps 0 to 1 onto an angle centered in rangeDeg.
func unitToAngle(u, rangeDeg float64) float64 {
	return u*rangeDeg - rangeDeg/2
}

// writeWide writes u as 16 bits to the coarse and optional fine slots.
func writeWide(slots []byte, coarse, fine uint32, u float64) {
	// Split the 16-bit level into its high and low bytes.
	var be [2]byte
	binary.BigEndian.PutUint16(be[:], uint16(math.Round(u*0xffff)))

	// Store the high byte coarse and the low byte fine.
	writeSlot(slots, coarse, be[0])
	writeSlot(slots, fine, be[1])
}

// readWide reads a 16-bit position from the coarse and optional fine slots.
func readWide(slots []byte, coarse, fine uint32) float64 {
	v := uint16(readSlot(slots, coarse))<<8 | uint16(readSlot(slots, fine))
	return float64(v) / 0xffff
}

// writeSlot writes b at the 1-based offset ch, ignoring unset or out of
// range offsets.
func writeSlot(slots []byte, ch uint32, b byte) {
	if ch != 0 && int(ch) <= len(slots) {
		slots[ch-1] = b
	}
}

// readSlot reads the 1-based offset ch, returning 0 for unset or out of
// range offsets.
func readSlot(slots []byte, ch uint32) byte {
	if ch != 0 && int(ch) <= len(slots) {
		return slots[ch-1]
	}
	return 0
}

// unitByte maps 0 to 1 onto an 8-bit level.
func unitByte(u float64) byte {
	return byte(math.Round(clamp01(u) * 255))
}

// clamp01 clamps v to [0, 1], mapping NaN to 0.
func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	return min(v, 1)
}

// slicesMax returns the largest slot offset.
func slicesMax(chs [8]uint32) uint32 {
	var m uint32
	for _, c := range chs {
		m = max(m, c)
	}
	return m
}
