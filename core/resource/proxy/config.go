//go:build !js

package proxy

import (
	"github.com/aperturerobotics/controllerbus/config"
)

// ConfigID is the configuration identifier for the resource proxy controller.
const ConfigID = ControllerID

// Validate validates the proxy configuration.
func (c *Config) Validate() error {
	if c.GetTargetUri() != "" {
		_, err := ParseRuntimeTarget(c.GetTargetUri())
		return err
	}
	return nil
}

// GetConfigID returns the unique configuration type identifier.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if this config equals another.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig(c, other)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
