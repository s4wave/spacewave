// Package camera serves the Device's camera track to authorized account peers.
package camera

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/net/protocol"
)

// ControllerID identifies the camera controller.
const ControllerID = "spacewave/device/camera"

// ConfigID identifies the camera controller configuration.
const ConfigID = ControllerID

// Validate requires the track's protocol and accepts a device path or an
// empty path for the test pattern. Frame keys must come from the camera's own
// Space.
func (c *Config) Validate() error {
	// Require the protocol viewers subscribe on.
	if err := protocol.ID(c.GetProtocolId()).Validate(); err != nil {
		return err
	}

	// Require a frame key engine to be the World engine of SpaceId.
	if engineID := c.GetFrameKeyEngineId(); engineID != "" {
		spaceID, ok := space.SpaceIdFromEngineId(engineID)
		if !ok || spaceID != c.GetSpaceId() {
			return errors.Errorf("frame key engine %q is not the world engine of space %q", engineID, c.GetSpaceId())
		}
	}
	return nil
}

// GetConfigID returns the camera controller's configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other selects the same camera configuration.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
