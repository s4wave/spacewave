// Package s4wave_tagdetector is the AprilTag detector Flowgraph node: it turns
// a picture track into a pose track of the SpatialFrames its node moves.
package s4wave_tagdetector

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ConfigID identifies the detector controller configuration.
const ConfigID = "spacewave/scene/tag-detector"

// Validate requires the World, the node, its Space, the pose track's
// protocol, the Device, and a camera with positive focal lengths.
func (c *Config) Validate() error {
	// Require the World and the node whose frames the detector moves.
	if c.GetEngineId() == "" {
		return world.ErrEmptyEngineID
	}
	if c.GetFlowgraphKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "flowgraph")
	}
	if c.GetNodeId() == "" {
		return errors.New("node id is empty")
	}
	if c.GetSpaceId() == "" {
		return errors.New("space id is empty")
	}

	// Require the pose track and the peer serving it.
	if err := protocol.ID(c.GetProtocolId()).Validate(); err != nil {
		return err
	}
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer")
	}

	// Require a picture track that names its Device, when one is connected.
	if in := c.GetInput(); in.SizeVT() != 0 {
		if _, err := peer.IDB58Decode(in.GetRemotePeerId()); err != nil {
			return errors.Wrap(err, "input peer")
		}
		if err := protocol.ID(in.GetProtocolId()).Validate(); err != nil {
			return errors.Wrap(err, "input")
		}
	}

	// Require a camera model and a decimation that is not negative.
	if c.GetCamera().GetFx() <= 0 || c.GetCamera().GetFy() <= 0 {
		return errors.New("camera focal lengths must be greater than zero")
	}
	if c.GetDecimate() < 0 {
		return errors.New("decimate is negative")
	}
	return nil
}

// GetConfigID returns the detector controller's configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other runs the same detector.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
