// Package s4wave_timeline_displaywall implements the display-wall Flowgraph
// node: a zero-bezel tiled pixel canvas placed on a SpatialFrame that renders
// 3D spatial trajectory cues from a Timeline as radial fields on its plane,
// and reports how much of each cue it covers so spatial lighting can take the
// cue over as it leaves the wall.
package s4wave_timeline_displaywall

import (
	"math"

	"github.com/pkg/errors"
)

const (
	// DefaultHandoffDepthM is the default wall-to-lighting handoff distance.
	DefaultHandoffDepthM = 0.5
	// DefaultCueRadiusM is the default field radius of a wall cue.
	DefaultCueRadiusM = 0.25
)

// Validate checks that the wall has a positive finite size, positive panel
// pixel dimensions, and a finite non-negative handoff depth.
func (g *WallGeometry) Validate() error {
	// Require a positive finite physical size.
	if !positiveFinite(g.GetWidthM()) || !positiveFinite(g.GetHeightM()) {
		return errors.New("display wall width_m and height_m must be positive and finite")
	}

	// Require panel pixel dimensions and a usable handoff depth.
	if g.GetTileWidthPx() == 0 || g.GetTileHeightPx() == 0 {
		return errors.New("display wall tile_width_px and tile_height_px must be positive")
	}
	if d := g.GetHandoffDepthM(); math.IsNaN(d) || math.IsInf(d, 0) || d < 0 {
		return errors.New("display wall handoff_depth_m must be finite and non-negative")
	}
	return nil
}

// Cols returns the panel column count, defaulting to 1.
func (g *WallGeometry) Cols() int {
	return int(max(g.GetTileCols(), 1))
}

// Rows returns the panel row count, defaulting to 1.
func (g *WallGeometry) Rows() int {
	return int(max(g.GetTileRows(), 1))
}

// HandoffDepth returns the handoff distance in meters, defaulting to
// DefaultHandoffDepthM.
func (g *WallGeometry) HandoffDepth() float64 {
	if d := g.GetHandoffDepthM(); d > 0 {
		return d
	}
	return DefaultHandoffDepthM
}

// Validate checks that the WallCue names a track and has a usable radius,
// color, and intensity.
func (c *WallCue) Validate() error {
	// Require a track and a finite non-negative radius and intensity.
	if c.GetTrackId() == "" {
		return errors.New("display wall cue track_id is empty")
	}
	for _, v := range []float64{c.GetRadiusM(), c.GetIntensity()} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return errors.Errorf("display wall cue %q: radius_m and intensity must be finite and non-negative", c.GetTrackId())
		}
	}

	// Check the optional color; an unset color validates as black.
	return c.GetColor().Validate()
}

// positiveFinite reports whether v is finite and greater than zero.
func positiveFinite(v float64) bool {
	return v > 0 && !math.IsInf(v, 0)
}
