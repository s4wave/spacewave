package transform_chksum

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
)

// Validate checks that the configured checksum type is one this transform
// computes, which is CRC32 or the unset default.
func (c *Config) Validate() error {
	if c.GetChksumType() != ChksumType_ChksumType_CRC32 &&
		c.GetChksumType() != ChksumType_ChksumType_UNKNOWN {
		return errors.Errorf("unknown checksum type: %v", c.GetChksumType().String())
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
	return true
}

// _ is a type assertion
var _ config.Config = (*Config)(nil)
