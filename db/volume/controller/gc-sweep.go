package volume_controller

import (
	"context"

	volume_collect "github.com/s4wave/spacewave/db/volume/collect"
)

// gcDelegator is implemented by a volume that views another controller's
// storage. That controller sees every owner's references and sweeps through the
// storage's own block store, so this controller tracks references and never
// collects.
type gcDelegator interface {
	// DelegatesGC marks the volume as a view of collected storage.
	DelegatesGC()
}

// runGCSweep runs the periodic collection goroutine. It waits for the volume
// to become ready, then collects it on the configured interval, as
// volume_collect.Run describes.
func (c *Controller) runGCSweep(ctx context.Context) error {
	// Choose the configured collection interval or disable volume collection.
	interval, err := c.config.ParseGCIntervalDur()
	if err != nil {
		c.le.WithError(err).Warn("invalid gc_interval_dur, using default")
		interval = defaultGCInterval
	}
	if interval == 0 || c.config.GCDisabled() {
		c.le.Debug("gc disabled")
		return nil
	}

	// Wait for the volume, and leave collection to the controller of the
	// storage a view reads.
	vol, err := c.GetVolume(ctx)
	if err != nil {
		return err
	}
	if _, ok := vol.(gcDelegator); ok {
		c.le.Debug("volume delegates gc, sweep disabled")
		return nil
	}
	return volume_collect.Run(ctx, c.le, vol, interval)
}
