package s4wave_timeline_safety

import (
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// HumanKeepOut defines a static or dynamic human keep-out sphere that agents
// must stay outside of during timeline execution.
type HumanKeepOut struct {
	// ID uniquely identifies this human or keep-out zone in violation reports.
	ID string
	// RadiusM is the minimum clearance radius in meters. Zero falls back to
	// VerifyOptions.HumanKeepOutRadiusM.
	RadiusM float64
	// Position is the static 3D position when Trajectory and PositionAt are nil.
	Position *s4wave_scene.Vec3
	// Trajectory optionally describes a moving human along a 3D motion curve.
	Trajectory *s4wave_timeline.MotionCurve3D
	// StartNs is the start timestamp for Trajectory.
	StartNs uint64
	// DurationNs is the active duration for Trajectory. Zero means always active.
	DurationNs uint64
	// PositionAt optionally computes a dynamic human position at timeNs.
	PositionAt func(timeNs uint64) (Vec3, bool)
}
