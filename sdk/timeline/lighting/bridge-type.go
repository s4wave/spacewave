package s4wave_timeline_lighting

import (
	"sync"
	"sync/atomic"
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline_sacn "github.com/s4wave/spacewave/sdk/timeline/sacn"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// Bridge aims patched fixtures at Timeline spatial tracks and emits their
// DMX512 universes as sACN. A fixture's dimmer carries the share of its cue
// that no Surface renders, so a cue crossfades from a display wall onto the
// lights as it leaves the wall.
type Bridge struct {
	// fixtures are the resolved fixtures in patch order.
	fixtures []*fixture
	// sender emits the universes.
	sender *s4wave_timeline_sacn.Sender
	// surfaces share cues with the fixtures.
	surfaces []Surface
	// live holds live SpatialFrame poses.
	live *s4wave_posetrack.Live
	// livePos adapts live for spatial track evaluation.
	livePos s4wave_timeline_safety.LivePositionFunc
	// refresh is the keep-alive refresh period.
	refresh time.Duration
	// nowFunc reads the local clock.
	nowFunc func() int64

	// timelineNs is the newest track/clock playhead.
	timelineNs atomic.Uint64
	// showing reports whether the runner state lights cues.
	showing atomic.Bool

	// mtx serializes solving and emission.
	mtx sync.Mutex
	// universes are the DMX512 slot buffers by universe.
	universes map[uint16][]byte
	// order lists the universes in ascending order.
	order []uint16
}
