package sobject

import (
	"github.com/s4wave/spacewave/db/kvtx"
)

// SOStateVersion identifies one accepted state and its provider obligations in
// one mount. Providers replace it whenever either changes. It is process-local.
type SOStateVersion struct {
	// identity distinguishes commits even when their state bytes are equal.
	identity *byte
}

// NewSOStateVersion returns a distinct accepted version.
func NewSOStateVersion() SOStateVersion { return SOStateVersion{identity: new(byte)} }

// SOStateCapture retains immutable accepted state and its complete version.
// Release ends its provider retention after preparation and conditional commit.
type SOStateCapture struct {
	// State is immutable while retained; preparation clones before mutation.
	State *SOState
	// Version includes history, provider obligations and the mount lifetime.
	Version SOStateVersion
	// Durability is the exact commit prefix of State, or the mount-load prefix.
	Durability kvtx.DurabilityPosition
	// Release relinquishes the retained provider entry.
	Release func()
}
