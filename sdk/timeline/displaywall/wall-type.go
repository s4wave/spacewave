package s4wave_timeline_displaywall

import s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"

// Wall is a flat zero-bezel display wall placed on a SpatialFrame. Its frame
// origin is the wall center, local +X points right, +Y points up, and +Z is
// the viewing normal. Panels abut with no gap, so one uniform pixel pitch
// spans the whole wall and a point crossing a panel seam moves one pixel per
// pitch. A Wall is immutable.
type Wall struct {
	// geom is the wall's validated geometry.
	geom *WallGeometry
	// pos is the frame origin in world space.
	pos s4wave_timeline_safety.Vec3
	// orient is the frame orientation in world space.
	orient s4wave_timeline_safety.Quat
	// pxW is the canvas width in pixels.
	pxW int
	// pxH is the canvas height in pixels.
	pxH int
	// pitchX is the horizontal pixel pitch in meters.
	pitchX float64
	// pitchY is the vertical pixel pitch in meters.
	pitchY float64
}
