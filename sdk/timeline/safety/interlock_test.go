package s4wave_timeline_safety

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	"gotest.tools/v3/assert"
)

// TestSubmitSetpointDuringEStopKeepsSafeLand verifies that a setpoint submitted
// while an ESTOP latches never replaces the safe-land setpoint.
func TestSubmitSetpointDuringEStopKeepsSafeLand(t *testing.T) {
	// Latch ESTOP from the clock read inside SubmitSetpoint.
	var si *SafetyInterlock
	stop := false
	si, err := NewSafetyInterlock(InterlockConfig{
		AgentID: "drone-01",
		Bounds:  defaultTestBounds(),
		NowFunc: func() int64 {
			if stop {
				stop = false
				si.EStop("operator red button")
			}
			return 1
		},
	})
	assert.NilError(t, err)
	assert.NilError(t, si.Arm())

	// Submit a valid setpoint and keep the descent in effect.
	stop = true
	err = si.SubmitSetpoint(Setpoint{TimelineNs: 1, Position: Vec3{Y: 4}, Orientation: IdentityQuat()})
	assert.ErrorIs(t, err, ErrInterlockEStopLatched)
	assert.Equal(t, si.Mode(), InterlockModeSafeLand)
	assert.Assert(t, si.ActiveSetpoint().SafeLand)
}

// TestSubmitSetpointRejectsNonFinite verifies that an interlock without local
// bounds still rejects a position no check can compare.
func TestSubmitSetpointRejectsNonFinite(t *testing.T) {
	// Arm an interlock without a geofence.
	si, err := NewSafetyInterlock(InterlockConfig{AgentID: "drone-01"})
	assert.NilError(t, err)
	assert.NilError(t, si.Arm())

	// Reject each position that is not finite.
	for _, pos := range []Vec3{{X: math.NaN()}, {Y: math.Inf(1)}, {Z: math.Inf(-1)}} {
		assert.ErrorIs(t, si.SubmitSetpoint(Setpoint{Position: pos}), ErrInterlockSetpointRejected)
	}
	assert.NilError(t, si.SubmitSetpoint(Setpoint{Position: Vec3{Y: 1}}))
}

// TestSafetyInterlockOriginCorner verifies that an interlock enforces a geofence
// whose lower corner is the origin.
func TestSafetyInterlockOriginCorner(t *testing.T) {
	// Arm an interlock whose box starts at the origin.
	bounds := defaultTestBounds()
	bounds.MinPosition = &s4wave_scene.Vec3{}
	si, err := NewSafetyInterlock(InterlockConfig{AgentID: "drone-01", Bounds: bounds})
	assert.NilError(t, err)
	assert.NilError(t, si.Arm())

	// Reject a setpoint outside it.
	err = si.SubmitSetpoint(Setpoint{TimelineNs: 1, Position: Vec3{X: -5, Y: 2}})
	assert.ErrorIs(t, err, ErrInterlockSetpointRejected)
}

// TestSafetyInterlockPersistedWatchdogTimeout verifies that an interlock that
// reloads its bounds from disk takes their heartbeat timeout too.
func TestSafetyInterlockPersistedWatchdogTimeout(t *testing.T) {
	// Persist bounds with a timeout that differs from the default.
	path := filepath.Join(t.TempDir(), "bounds.pb")
	bounds := defaultTestBounds()
	bounds.HeartbeatTimeoutMs = 80
	assert.NilError(t, SaveLocalBounds(path, bounds))

	// Start from the persisted bounds alone.
	si, err := NewSafetyInterlock(InterlockConfig{AgentID: "drone-01", PersistPath: path})
	assert.NilError(t, err)
	assert.Equal(t, si.WatchdogTimeout(), 80*time.Millisecond)
}
