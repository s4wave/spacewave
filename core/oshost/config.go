package oshost

import (
	"github.com/aperturerobotics/controllerbus/config"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// ControllerID identifies the Space-scoped OS services host controller.
const ControllerID = "spacewave/device/os-host"

// ConfigID identifies the Space-scoped OS services host controller config.
const ConfigID = ControllerID

// Validate requires a valid Space shared object ID.
func (c *Config) Validate() error {
	_, err := s4wave_device.OSServicesProtocolID(c.GetSpaceId())
	return err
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
