package volume_sqlite

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
)

// ControllerID identifies the Sqlite volume controller.
const ControllerID = "hydra/volume/sqlite"

// Version is the version of the sqlite implementation.
var Version = controller.MustParseVersion("0.0.1")

// ConfigID is the id attached to the config objects.
var ConfigID = ControllerID

// NewConfig constructs the configuration with the path and table.
func NewConfig(path string, table string) *Config {
	return &Config{
		Path:  path,
		Table: table,
	}
}

// Validate checks that the configuration names its store and that a Volume
// skipping its child lists has collection off.
func (c *Config) Validate() error {
	// Require the store's path, table and key options.
	if c.GetPath() == "" {
		return errors.New("path must be specified")
	}
	if c.GetTable() == "" {
		return errors.New("table must be specified")
	}
	if err := c.GetKvKeyOpts().Validate(); err != nil {
		return err
	}

	// A Volume that skips its child lists must never collect.
	if c.GetStoreConfig().GetSkipChildLists() && !c.GetVolumeConfig().GCDisabled() {
		return errors.New("store_config.skip_child_lists requires volume_config.gc_interval_dur \"0\"")
	}
	return nil
}

// GetConfigID returns the unique string for this configuration type.
// This string is stored with the encoded config.
func (c *Config) GetConfigID() string {
	return ControllerID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig(c, other)
}

// _ is a type assertion
var _ config.Config = (*Config)(nil)
