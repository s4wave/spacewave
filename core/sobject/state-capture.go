package sobject

import (
	"github.com/s4wave/spacewave/db/kvtx"
)

// SOStateCapture retains immutable accepted state and its complete version.
// Release ends its provider retention after preparation and conditional commit.
type SOStateCapture struct {
	// State is immutable while retained; preparation clones before mutation.
	State *SOState
	// Phase says whether State is content or authority alone.
	Phase SOHeldPhase
	// Version includes history, provider obligations and the mount lifetime.
	Version SOStateVersion
	// Durability is the exact commit prefix of State, or the mount-load prefix.
	Durability kvtx.DurabilityPosition
	// Release relinquishes the retained provider entry.
	Release func()
}
