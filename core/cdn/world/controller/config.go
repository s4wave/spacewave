package cdn_world_controller

import (
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
)

// ConfigID is the string used to identify this config object.
const ConfigID = ControllerID

// NewConfig constructs a new config.
func NewConfig(engineID, spaceID, cdnBaseURL string) *Config {
	return &Config{
		EngineId:   engineID,
		SpaceId:    spaceID,
		CdnBaseUrl: cdnBaseURL,
	}
}

// Validate validates the configuration.
func (c *Config) Validate() error {
	// Require the engine, Space, and CDN endpoint for World synchronization.
	if c.GetEngineId() == "" {
		return errors.New("engine_id cannot be empty")
	}
	if c.GetSpaceId() == "" {
		return errors.New("space_id cannot be empty")
	}
	if c.GetCdnBaseUrl() == "" {
		return errors.New("cdn_base_url cannot be empty")
	}

	// Validate pointer lifetime and block store writeback configuration.
	if _, err := c.ParsePointerTTLDur(); err != nil {
		return errors.Wrap(err, "pointer_ttl_dur")
	}
	if c.GetWritebackWindowBytes() < 0 {
		return errors.New("writeback_window_bytes cannot be negative")
	}
	if c.GetSuppliedBlockStoreId() != "" && c.GetCacheBlockStoreId() != "" {
		return errors.New("supplied_block_store_id and cache_block_store_id are mutually exclusive")
	}
	if c.GetPointerVolumeId() != "" && c.GetSuppliedBlockStoreId() == "" {
		return errors.New("pointer_volume_id requires supplied_block_store_id")
	}

	// Require each trusted checkpoint signer to be a peer ID.
	if _, err := c.ParseCheckpointSignerPeerIds(); err != nil {
		return errors.Wrap(err, "checkpoint_signer_peer_ids")
	}
	return nil
}

// ParseCheckpointSignerPeerIds parses the trusted checkpoint signers.
func (c *Config) ParseCheckpointSignerPeerIds() ([]peer.ID, error) {
	return confparse.ParsePeerIDs(c.GetCheckpointSignerPeerIds(), false)
}

// ParsePointerTTLDur parses the root pointer TTL field.
func (c *Config) ParsePointerTTLDur() (time.Duration, error) {
	return confparse.ParseDuration(c.GetPointerTtlDur())
}

// GetConfigID returns the unique string for this configuration type.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig[*Config](c, other)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
