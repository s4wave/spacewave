//go:build !js

package spacewave_cli

import (
	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

// volumeCacheBytesEnv sets the block cache budget, as --volume-cache-bytes does.
const volumeCacheBytesEnv = "SPACEWAVE_VOLUME_CACHE_BYTES"

// VolumeCache is the s4db block cache budget serve gives each Volume its bus
// opens. The budget bounds the decoded run blocks, index blocks and filters
// one Volume keeps in memory, so a process holds up to the budget once per
// open Volume. Zero keeps the store's default.
type VolumeCache struct {
	// bytes is the operator's budget, zero for the default.
	bytes int64
}

// NewVolumeCache constructs a VolumeCache that keeps the store's default.
func NewVolumeCache() *VolumeCache {
	return &VolumeCache{}
}

// BuildFlags returns the budget flag.
func (c *VolumeCache) BuildFlags() []cli.Flag {
	return []cli.Flag{
		&cli.Int64Flag{
			Name:        "volume-cache-bytes",
			Usage:       "s4db block cache budget for each open volume, in bytes; 0 keeps the default",
			EnvVars:     []string{volumeCacheBytesEnv},
			Destination: &c.bytes,
		},
	}
}

// ConfigureVolume sets the budget on an s4db Volume's config. A budget of zero
// leaves the config's own value. A negative budget is passed through, and the
// Volume config's validation refuses it.
func (c *VolumeCache) ConfigureVolume(_ string, conf config.Config) {
	volumeConf, ok := conf.(*volume_s4db.Config)
	if !ok || c.bytes == 0 {
		return
	}
	volumeConf.CacheBytes = c.bytes
}
