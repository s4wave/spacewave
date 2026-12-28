package s4wave_timeline_displaywall

import (
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// RendererConfig configures a display-wall Renderer.
type RendererConfig struct {
	// Timeline supplies the spatial tracks the cues render.
	Timeline *s4wave_timeline.Timeline
	// Wall is the wall at its SpatialFrame placement.
	Wall *Wall
	// FrameKey is the wall's SpatialFrame key; a live pose of it on track/pose
	// moves the wall.
	FrameKey string
	// Cues are the spatial tracks rendered on the wall.
	Cues []*WallCue
	// Live supplies live SpatialFrame poses. Nil builds a private registry.
	Live *s4wave_posetrack.Live
	// FrameInterval is the render period. Zero uses DefaultFrameInterval.
	FrameInterval time.Duration
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}
