package s4wave_timeline_displaywall

import (
	"image"
	"math"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// PixelHit locates a 3D point on a Wall's pixel canvas.
type PixelHit struct {
	// X is the continuous canvas column of the point's projection, where pixel
	// x covers [x, x+1).
	X float64
	// Y is the continuous canvas row of the point's projection, top down.
	Y float64
	// DepthM is the signed distance from the wall plane along +Z, in meters.
	DepthM float64
	// Inside reports whether the projection falls on the active area.
	Inside bool
	// Tile is the panel index in row-major order, or -1 when outside.
	Tile int
	// TileX is the column inside the panel.
	TileX int
	// TileY is the row inside the panel.
	TileY int
}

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

// NewWall places a wall with geometry geom on a SpatialFrame whose world
// transform is placement. A nil placement puts the wall at the origin.
func NewWall(geom *WallGeometry, placement *s4wave_scene.Transform) (*Wall, error) {
	// Validate the geometry and size the canvas from the panel tiling.
	if err := geom.Validate(); err != nil {
		return nil, err
	}
	pxW := geom.Cols() * int(geom.GetTileWidthPx())
	pxH := geom.Rows() * int(geom.GetTileHeightPx())
	w := &Wall{
		geom:   geom.CloneVT(),
		pxW:    pxW,
		pxH:    pxH,
		pitchX: geom.GetWidthM() / float64(pxW),
		pitchY: geom.GetHeightM() / float64(pxH),
	}

	// Place the wall on its frame transform.
	return w.WithPlacement(
		s4wave_timeline_safety.Vec3FromProto(placement.GetPosition()),
		s4wave_timeline_safety.QuatFromProto(placement.GetOrientation()),
	), nil
}

// WithPlacement returns a copy of the wall moved to a new frame pose.
func (w *Wall) WithPlacement(pos s4wave_timeline_safety.Vec3, orient s4wave_timeline_safety.Quat) *Wall {
	moved := *w
	moved.pos, moved.orient = pos, orient.Normalize()
	return &moved
}

// Geometry returns the wall's geometry.
func (w *Wall) Geometry() *WallGeometry {
	return w.geom
}

// Bounds returns the canvas rectangle.
func (w *Wall) Bounds() image.Rectangle {
	return image.Rect(0, 0, w.pxW, w.pxH)
}

// NewCanvas allocates a black canvas sized to the wall.
func (w *Wall) NewCanvas() *image.RGBA {
	return image.NewRGBA(w.Bounds())
}

// TileBounds returns the canvas rectangle of panel tile in row-major order.
func (w *Wall) TileBounds(tile int) image.Rectangle {
	tw, th := int(w.geom.GetTileWidthPx()), int(w.geom.GetTileHeightPx())
	col, row := tile%w.geom.Cols(), tile/w.geom.Cols()
	return image.Rect(col*tw, row*th, (col+1)*tw, (row+1)*th)
}

// ToLocal converts a world point into the wall frame.
func (w *Wall) ToLocal(p s4wave_timeline_safety.Vec3) s4wave_timeline_safety.Vec3 {
	return w.orient.Conjugate().Rotate(p.Sub(w.pos))
}

// ToWorld converts a wall-frame point into world space.
func (w *Wall) ToWorld(l s4wave_timeline_safety.Vec3) s4wave_timeline_safety.Vec3 {
	return w.orient.Rotate(l).Add(w.pos)
}

// PixelCenter returns the world position of the center of canvas pixel x, y.
func (w *Wall) PixelCenter(x, y int) s4wave_timeline_safety.Vec3 {
	return w.ToWorld(s4wave_timeline_safety.Vec3{
		X: (float64(x)+0.5)*w.pitchX - w.geom.GetWidthM()/2,
		Y: w.geom.GetHeightM()/2 - (float64(y)+0.5)*w.pitchY,
	})
}

// Locate projects p along the wall normal onto the canvas.
func (w *Wall) Locate(p s4wave_timeline_safety.Vec3) PixelHit {
	// Map the local plane coordinates to continuous canvas pixels.
	l := w.ToLocal(p)
	hit := PixelHit{
		X:      (l.X + w.geom.GetWidthM()/2) / w.pitchX,
		Y:      (w.geom.GetHeightM()/2 - l.Y) / w.pitchY,
		DepthM: l.Z,
		Tile:   -1,
	}

	// Resolve the panel and panel-local pixel when the point is on the wall.
	px, py := int(math.Floor(hit.X)), int(math.Floor(hit.Y))
	if px < 0 || py < 0 || px >= w.pxW || py >= w.pxH {
		return hit
	}
	tw, th := int(w.geom.GetTileWidthPx()), int(w.geom.GetTileHeightPx())
	hit.Inside = true
	hit.Tile = (py/th)*w.geom.Cols() + px/tw
	hit.TileX, hit.TileY = px%tw, py%th
	return hit
}

// Coverage returns how much of a cue at world point p the wall renders, from
// 1 on the active area down to 0 at the handoff depth away from it. The
// falloff uses the distance to the active rectangle, so it is continuous
// across the wall's edges and its plane. Spatial lighting renders the rest.
func (w *Wall) Coverage(p s4wave_timeline_safety.Vec3) float64 {
	// Measure the distance from p to the active rectangle.
	l := w.ToLocal(p)
	dx := max(math.Abs(l.X)-w.geom.GetWidthM()/2, 0)
	dy := max(math.Abs(l.Y)-w.geom.GetHeightM()/2, 0)
	d := math.Sqrt(dx*dx + dy*dy + l.Z*l.Z)

	// Ease from full coverage to none across the handoff depth.
	s := d / w.geom.HandoffDepth()
	if s >= 1 {
		return 0
	}
	return 1 - s*s*(3-2*s)
}
