package s4wave_timeline_runner

import (
	"sync"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// TimelineRun manages the explicit state machine (STOPPED, SIMULATING, ARMED,
// RUNNING, HOLDING, ESTOP) and WAIT_OPERATOR segment gates for one Timeline.
type TimelineRun struct {
	mu         sync.Mutex
	state      TimelineRunState
	timeline   *s4wave_timeline.Timeline
	safetyOpts s4wave_timeline_safety.VerifyOptions
	lastReport *s4wave_timeline_safety.VerificationReport
	// verifiedTimeline is the timeline that last passed verification. Arming
	// requires it to be the current timeline.
	verifiedTimeline *s4wave_timeline.Timeline
	timelineNs       uint64
	gates            []*s4wave_timeline.Segment
	releasedGates    map[string]struct{}
	holdingSegmentID string
	holdingGateLabel string
	holdingReason    GateHoldReason
	holdingPortName  string
	signals          map[string]*ConditionSignal
	estopLatched     bool
	estopReason      string
}
