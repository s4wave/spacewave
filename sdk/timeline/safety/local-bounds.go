package s4wave_timeline_safety

import s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"

// LocalBounds holds an immutable, device-local snapshot of SafetyBounds and
// dynamic keep-out zones that stays enforced even if the runner disconnects.
type LocalBounds struct {
	// Bounds is the cloned protobuf SafetyBounds.
	Bounds *s4wave_timeline.SafetyBounds
	// HumanKeepOuts are locally cached keep-out zones.
	HumanKeepOuts []HumanKeepOut
	// HumanKeepOutRadiusM is the default keep-out radius in meters.
	HumanKeepOutRadiusM float64
}
