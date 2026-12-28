package s4wave_timeline_displaywall

import (
	"sync/atomic"
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// Renderer evaluates a Timeline's spatial trajectory cues at the track/clock
// playhead and renders them as radial fields on a Wall's pixel canvas.
type Renderer struct {
	// base is the wall at its configured placement.
	base *Wall
	// frameKey is the wall's SpatialFrame key.
	frameKey string
	// cues are the resolved cues in configuration order.
	cues []wallCue
	// live holds live SpatialFrame poses.
	live *s4wave_posetrack.Live
	// livePos adapts live for spatial track evaluation.
	livePos s4wave_timeline_safety.LivePositionFunc
	// interval is the render period.
	interval time.Duration
	// nowFunc reads the local clock.
	nowFunc func() int64

	// timelineNs is the newest track/clock playhead.
	timelineNs atomic.Uint64
	// showing reports whether the runner state shows cues.
	showing atomic.Bool
}
