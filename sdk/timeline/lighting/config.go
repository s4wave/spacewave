package s4wave_timeline_lighting

import (
	"net"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ConfigID identifies the spatial-lighting controller configuration.
const ConfigID = "spacewave/timeline/spatial-lighting"

// maxPriority is the highest E1.31 source priority.
const maxPriority = 200

// Validate checks that the spatial-lighting Config is well-formed.
func (c *Config) Validate() error {
	// Validate required engine, timeline, flowgraph, node, and peer identifiers.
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
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer id")
	}

	// Validate the patch and the sACN output settings.
	if err := c.GetPatch().Validate(); err != nil {
		return err
	}
	if dst := c.GetDestination(); dst != "" {
		if _, _, err := net.SplitHostPort(dst); err != nil {
			return errors.Wrap(err, "sacn destination")
		}
	}
	if c.GetPriority() > maxPriority {
		return errors.Errorf("sacn priority %d exceeds %d", c.GetPriority(), maxPriority)
	}

	// Validate the optional upstream track inputs.
	if err := validateTrackInput("clock", c.GetClockInput()); err != nil {
		return err
	}
	return validateTrackInput("pose", c.GetPoseInput())
}

// validateTrackInput validates an optional upstream TrackInput connection.
func validateTrackInput(name string, in *TrackInput) error {
	// Allow unconnected optional inputs; validate peer and protocol when set.
	if in.SizeVT() == 0 {
		return nil
	}
	if _, err := peer.IDB58Decode(in.GetRemotePeerId()); err != nil {
		return errors.Wrapf(err, "%s input remote peer", name)
	}
	if err := protocol.ID(in.GetProtocolId()).Validate(); err != nil {
		return errors.Wrapf(err, "%s input protocol", name)
	}
	return nil
}

// RefreshInterval returns the keep-alive refresh period, defaulting to
// DefaultRefreshInterval.
func (c *Config) RefreshInterval() time.Duration {
	if ms := c.GetRefreshIntervalMs(); ms != 0 {
		return time.Duration(ms) * time.Millisecond //nolint:gosec // an interval past 292 years wraps.
	}
	return DefaultRefreshInterval
}

// GetConfigID returns the spatial-lighting controller configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other configures the same spatial-lighting
// node.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
