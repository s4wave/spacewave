// Package s4wave_timeline_dronesim implements the drone-sim Flowgraph node
// type subscribing to track/clock, simulating a 20-drone swarm where each
// drone is guarded by a device-local SafetyInterlock, publishing live poses on
// track/pose, and recording trajectories for clean replay.
package s4wave_timeline_dronesim

import (
	"math"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// ConfigID identifies the drone-sim controller configuration.
const ConfigID = "spacewave/timeline/drone-sim"

// DefaultDroneCount is the default number of simulated drones in a swarm.
const DefaultDroneCount uint32 = 20

// DefaultTickIntervalMs is the default simulation tick period in ms (50 Hz).
const DefaultTickIntervalMs uint64 = 20

// DefaultWatchdogTimeoutMs is the default device-local watchdog timeout in ms.
const DefaultWatchdogTimeoutMs uint64 = 150

// Validate checks that Config names the World engine, Timeline, Flowgraph node,
// Device peer, and valid optional clock input and poses output protocols.
func (c *Config) Validate() error {
	// Require the World engine, Timeline object, and Flowgraph node identity.
	if c.GetEngineId() == "" {
		return world.ErrEmptyEngineID
	}
	if c.GetTimelineKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "timeline")
	}
	if c.GetFlowgraphKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "flowgraph")
	}
	if c.GetNodeId() == "" {
		return errors.New("node_id is empty")
	}

	// Validate the local peer ID and optional clock input / poses output protocols.
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer")
	}
	if ci := c.GetClockInput(); ci.SizeVT() != 0 {
		if _, err := peer.IDB58Decode(ci.GetRemotePeerId()); err != nil {
			return errors.Wrap(err, "clock input remote peer")
		}
		if err := protocol.ID(ci.GetProtocolId()).Validate(); err != nil {
			return errors.Wrap(err, "clock input protocol")
		}
	}
	if pid := c.GetPosesProtocolId(); pid != "" {
		if err := protocol.ID(pid).Validate(); err != nil {
			return errors.Wrap(err, "poses output protocol")
		}
	}
	return nil
}

// EffectiveDroneCount returns DroneCount, defaulting to DefaultDroneCount (20).
func (c *Config) EffectiveDroneCount() int {
	if n := c.GetDroneCount(); n > 0 {
		return int(n)
	}
	return int(DefaultDroneCount)
}

// TickInterval returns the simulation step period, defaulting to 20 ms.
func (c *Config) TickInterval() time.Duration {
	ms := c.GetTickIntervalMs()
	if ms == 0 {
		ms = DefaultTickIntervalMs
	}
	return time.Duration(min(ms, uint64(math.MaxInt64/time.Millisecond))) * time.Millisecond
}

// WatchdogTimeout returns the interlock watchdog timeout, capped at 250 ms.
func (c *Config) WatchdogTimeout() time.Duration {
	// Default unset timeout to DefaultWatchdogTimeoutMs and cap at 250 ms.
	ms := c.GetWatchdogTimeoutMs()
	if ms == 0 {
		ms = DefaultWatchdogTimeoutMs
	}
	maxMs := uint64(s4wave_timeline_safety.MaxWatchdogTimeout / time.Millisecond)
	if ms > maxMs {
		ms = maxMs
	}
	return time.Duration(ms) * time.Millisecond
}

// GetConfigID returns the drone-sim controller configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other configures the same drone-sim node.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
