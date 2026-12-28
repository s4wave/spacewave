// Package s4wave_timeline_runner implements the timeline-runner Flowgraph node
// type, the explicit TimelineRun state machine, the standing TimelineRunService
// with exclusive control leases, and Bifrost RTT offset clock synchronization.
package s4wave_timeline_runner

import (
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ConfigID identifies the timeline-runner controller configuration.
const ConfigID = "spacewave/timeline/runner"

// DefaultSyncIntervalMs is the default Bifrost RTT clock sync interval in ms.
const DefaultSyncIntervalMs uint64 = 250

// DefaultLeaseTTLMs is the default control lease duration in milliseconds.
const DefaultLeaseTTLMs uint64 = 15000

// MaxLeaseTTLMs bounds any configured or requested control lease duration.
const MaxLeaseTTLMs uint64 = 3_600_000

// Validate checks that Config names the World engine, controlled Timeline,
// Flowgraph node, Device peer, and valid optional protocol IDs.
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

	// Require a valid local Device peer ID and valid optional protocol IDs.
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer")
	}
	if pid := c.GetClockProtocolId(); pid != "" {
		if err := protocol.ID(pid).Validate(); err != nil {
			return errors.Wrap(err, "clock protocol")
		}
	}
	if pid := c.GetRunProtocolId(); pid != "" {
		if err := protocol.ID(pid).Validate(); err != nil {
			return errors.Wrap(err, "run protocol")
		}
	}
	return nil
}

// SyncInterval returns the clock sync probe interval, defaulting to
// DefaultSyncIntervalMs when unset.
func (c *Config) SyncInterval() time.Duration {
	ms := c.GetSyncIntervalMs()
	if ms == 0 {
		ms = DefaultSyncIntervalMs
	}
	return time.Duration(ms) * time.Millisecond
}

// LeaseTTL returns the control lease duration, defaulting to DefaultLeaseTTLMs
// when unset.
func (c *Config) LeaseTTL() time.Duration {
	ms := c.GetLeaseTtlMs()
	if ms == 0 {
		ms = DefaultLeaseTTLMs
	}
	return time.Duration(min(ms, MaxLeaseTTLMs)) * time.Millisecond
}

// GetConfigID returns the timeline-runner controller configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other configures the same timeline-runner.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
