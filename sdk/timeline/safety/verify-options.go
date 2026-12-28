package s4wave_timeline_safety

import s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"

// VerifyOptions configures additional static safety checks beyond the
// Timeline's embedded SafetyBounds proto.
type VerifyOptions struct {
	// BoundsOverride optionally replaces tl.GetSafetyBounds() during verification.
	BoundsOverride *s4wave_timeline.SafetyBounds
	// MinSeparationM enforces a minimum Euclidean distance in meters between any
	// two active spatial tracks. Zero disables inter-agent separation checks.
	MinSeparationM float64
	// HumanKeepOutRadiusM is the default keep-out radius in meters for entries
	// in HumanKeepOuts whose own RadiusM is zero.
	HumanKeepOutRadiusM float64
	// HumanKeepOuts lists static or dynamic human keep-out zones to enforce.
	HumanKeepOuts []HumanKeepOut
	// SampleStepNs sets the curve sampling interval in nanoseconds. Zero uses
	// DefaultSampleStepNs (50 ms).
	SampleStepNs uint64
}
