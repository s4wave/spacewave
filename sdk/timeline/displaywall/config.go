package s4wave_timeline_displaywall

import (
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ConfigID identifies the display-wall controller configuration.
const ConfigID = "spacewave/timeline/display-wall"

// Validate checks that the display-wall Config is well-formed.
func (c *Config) Validate() error {
	// Validate required engine, timeline, flowgraph, node, peer, and frame
	// identifiers.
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
	if c.GetFrameKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "display wall frame")
	}

	// Validate the wall geometry and each cue.
	if err := c.GetGeometry().Validate(); err != nil {
		return err
	}
	for _, cue := range c.GetCues() {
		if err := cue.Validate(); err != nil {
			return err
		}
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

// FrameInterval returns the render period, defaulting to DefaultFrameInterval.
func (c *Config) FrameInterval() time.Duration {
	if ms := c.GetFrameIntervalMs(); ms != 0 {
		return time.Duration(ms) * time.Millisecond //nolint:gosec // an interval past 292 years wraps.
	}
	return DefaultFrameInterval
}

// GetConfigID returns the display-wall controller configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other configures the same display-wall node.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
