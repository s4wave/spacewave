// Package camera serves the Device's camera track to authorized account peers.
package camera

import (
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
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
		spaceID, ok := spaceIDFromEngineID(engineID)
		if !ok || spaceID != c.GetSpaceId() {
			return errors.Errorf("frame key engine %q is not the world engine of space %q", engineID, c.GetSpaceId())
		}
	}
	return nil
}

// spaceIDFromEngineID extracts the Space shared object ID from a Space world
// engine ID ("space/<provider>/<account>/<space-id>").
func spaceIDFromEngineID(engineID string) (string, bool) {
	// Reject any raw ASCII control byte before parsing path segments.
	for i := range len(engineID) {
		if engineID[i] < 0x20 || engineID[i] == 0x7f {
			return "", false
		}
	}

	// Require the Space body type and exactly three valid non-dot segments.
	rest, ok := strings.CutPrefix(engineID, "space/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return "", false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return parts[2], true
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
