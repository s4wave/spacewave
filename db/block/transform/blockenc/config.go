package transform_blockenc

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/util/blockenc"
)

// Validate checks the configured key size against the block encryption and
// that the block encryption settings are themselves well formed.
func (c *Config) Validate() error {
	if err := c.GetBlockEnc().Validate(); err != nil {
		return err
	}
	if err := blockenc.ValidateKeySize(c.GetBlockEnc(), len(c.GetKey())); err != nil {
		return err
	}
	return nil
}

// GetConfigID returns the unique string for this configuration type.
// This string is stored with the encoded config.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig[*Config](c, other)
}

// _ is a type assertion
var _ config.Config = (*Config)(nil)
