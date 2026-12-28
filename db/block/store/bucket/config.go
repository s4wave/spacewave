package block_store_bucket

import (
	"github.com/aperturerobotics/controllerbus/config"
	block_store "github.com/s4wave/spacewave/db/block/store"
)

// ConfigID is the string used to identify this config object.
const ConfigID = ControllerID

// Validate checks that the store ID is set and that the bucket configuration
// it carries is itself valid.
func (c *Config) Validate() error {
	if c.GetBlockStoreId() == "" {
		return block_store.ErrBlockStoreIDEmpty
	}
	if err := c.GetBucketConfig().Validate(); err != nil {
		return err
	}
	return nil
}

// GetConfigID returns the unique string for this configuration type.
// This string is stored with the encoded config.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the other config is equal.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig[*Config](c, other)
}

// _ is a type assertion
var _ config.Config = (*Config)(nil)
