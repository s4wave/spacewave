package paper

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/protocol"
)

// ControllerID identifies the controller that serves printers and scanners.
const ControllerID = "spacewave/device/paper"

// ConfigID identifies the controller's config.
const ConfigID = ControllerID

// ProtocolID returns the protocol of the controller shown as a Device
// capability.
func ProtocolID(capabilityID string) protocol.ID {
	return protocol.ID("spacewave/paper/1/" + capabilityID)
}

// Validate requires the Space, its World engine, the Device's object and a valid
// protocol ID.
func (c *Config) Validate() error {
	if c.GetSpaceId() == "" {
		return errors.New("space_id is required")
	}
	if c.GetEngineId() == "" {
		return errors.New("engine_id is required")
	}
	if c.GetDeviceObjectKey() == "" {
		return errors.New("device_object_key is required")
	}
	return errors.Wrap(protocol.ID(c.GetProtocolId()).Validate(), "protocol_id")
}

// GetConfigID returns the unique string for this configuration type.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(c2 config.Config) bool {
	return config.EqualsConfig[*Config](c, c2)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
