package s4wave_timeline_dronefollower

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// errLinkDown is the failure of a MAVLink transport that is down.
var errLinkDown = errors.New("link down")

// hookTransport records the command of each MAVLink COMMAND_LONG frame and
// answers it with onSend.
type hookTransport struct {
	// commands lists the commands sent.
	commands []uint16
	// onSend decides the result of one command.
	onSend func(command uint16) error
}

// SendFrame records the frame's command and returns the hook's result.
func (h *hookTransport) SendFrame(_ context.Context, frame []byte) error {
	_, cmd, err := DecodeCommandLong(frame)
	if err != nil {
		return err
	}
	h.commands = append(h.commands, cmd.Command)
	return h.onSend(cmd.Command)
}

// newPX4Follower builds a follower that flies a PX4 vehicle over transport.
func newPX4Follower(t *testing.T, transport *hookTransport) *Follower {
	t.Helper()
	px4, err := NewPX4Controller(PX4Config{Transport: transport})
	assert.NilError(t, err)
	follower, err := NewFollower(FollowerConfig{
		AgentID:    "drone-1",
		FrameKey:   "frame/drone-1",
		Timeline:   buildTestFlightTimeline(1_000_000_000),
		Controller: px4,
	})
	assert.NilError(t, err)
	return follower
}

// TestFollowerRetriesEmergencyLand verifies that a safe-land command the link
// dropped is sent again on the next control step, and only until it is sent.
func TestFollowerRetriesEmergencyLand(t *testing.T) {
	// Drop the first land command of an armed vehicle.
	drop := true
	transport := &hookTransport{onSend: func(command uint16) error {
		if command == MAVCmdNavLand && drop {
			drop = false
			return errLinkDown
		}
		return nil
	}}
	follower := newPX4Follower(t, transport)
	assert.NilError(t, follower.Arm(t.Context()))
	follower.TriggerEStop(t.Context(), "test")

	// Step until well after the land command got through.
	for range 3 {
		follower.Step(t.Context(), time.Now().UnixNano())
	}
	assert.DeepEqual(t, transport.commands, []uint16{MAVCmdComponentArmDisarm, MAVCmdNavLand, MAVCmdNavLand})
}

// TestFollowerArmFailureLeavesInterlockIdle verifies that a vehicle that did not
// arm does not leave the interlock active, so the next clock sample arms again.
func TestFollowerArmFailureLeavesInterlockIdle(t *testing.T) {
	// Fail the first arm command.
	fail := true
	transport := &hookTransport{onSend: func(uint16) error {
		if fail {
			return errLinkDown
		}
		return nil
	}}
	follower := newPX4Follower(t, transport)
	assert.ErrorIs(t, follower.Arm(t.Context()), errLinkDown)
	assert.Equal(t, follower.Interlock().Mode(), s4wave_timeline_safety.InterlockModeIdle)

	// Arm once the link is back.
	fail = false
	assert.NilError(t, follower.Arm(t.Context()))
	assert.Equal(t, follower.Interlock().Mode(), s4wave_timeline_safety.InterlockModeActive)
}

// TestFollowerLandsAfterEStopDuringArm verifies that an ESTOP that latches while
// the arm command is on the link ends in a land command, not an armed vehicle.
func TestFollowerLandsAfterEStopDuringArm(t *testing.T) {
	// Latch ESTOP before the arm command returns.
	var follower *Follower
	transport := &hookTransport{onSend: func(command uint16) error {
		if command == MAVCmdComponentArmDisarm {
			follower.TriggerEStop(t.Context(), "test")
		}
		return nil
	}}
	follower = newPX4Follower(t, transport)

	// Refuse the arm and land last.
	assert.ErrorIs(t, follower.Arm(t.Context()), s4wave_timeline_safety.ErrInterlockEStopLatched)
	assert.Equal(t, transport.commands[len(transport.commands)-1], MAVCmdNavLand)
	assert.Assert(t, follower.Controller().Telemetry().EmergencyLanding)
}

// TestFollowerKeepsEStopWhilePX4Airborne verifies that the localization pose
// reaches a PX4 controller, whose link has no telemetry, so a vehicle still in
// the air does not read as landed and ESTOP stays latched.
func TestFollowerKeepsEStopWhilePX4Airborne(t *testing.T) {
	// Observe the vehicle hovering at 3 m and stop it.
	follower := newPX4Follower(t, &hookTransport{onSend: func(uint16) error { return nil }})
	assert.NilError(t, follower.Arm(t.Context()))
	assert.Assert(t, follower.HandleLocalizationPose(&s4wave_posetrack.Pose{
		FrameKey:  "frame/drone-1",
		Transform: &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{Y: 3}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
	}))
	follower.TriggerEStop(t.Context(), "test")
	follower.Step(t.Context(), time.Now().UnixNano())

	// Keep the stop latched in the air.
	assert.Equal(t, follower.Controller().Telemetry().Position.Y, 3.0)
	assert.ErrorIs(t, follower.ClearEStop(), s4wave_timeline_safety.ErrInterlockNotSafeToClear)
}

// TestConfigTickIntervalBounded verifies that a tick interval past the longest
// Duration stays positive, which a ticker requires.
func TestConfigTickIntervalBounded(t *testing.T) {
	conf := &Config{TickIntervalMs: math.MaxInt64/1_000_000 + 1}
	assert.Assert(t, conf.TickInterval() > 0)
}
