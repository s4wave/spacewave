package wasivm_plugin

import (
	"context"

	s4wave_vm "github.com/s4wave/spacewave/sdk/vm"
)

// downloads watches the reads a run makes from the CDN for its root
// filesystem.
//
// A published image's CDN mount is shared by every VM on it and by its
// background fill, so the counts cover the reads of all of them.
type downloads struct {
	// mount is the shared mount of the root filesystem's CDN Space, or nil
	// when the root filesystem lives in the Space.
	mount *cdnMount
}

// newDownloads watches the reads of mount, which may be nil.
func newDownloads(mount *cdnMount) *downloads {
	return &downloads{mount: mount}
}

// snapshot returns the run's downloads so far.
func (d *downloads) snapshot() *s4wave_vm.WasiVmDownloads {
	if d.mount == nil {
		return &s4wave_vm.WasiVmDownloads{}
	}
	stats := d.mount.world.Store.SnapshotStats()
	return &s4wave_vm.WasiVmDownloads{
		Remote:   true,
		InFlight: uint32(stats.InFlightFetches),                                      //nolint:gosec // counts are never negative.
		Bytes:    uint64(stats.RangeResponseBytes + stats.FullResponseFallbackBytes), //nolint:gosec // counts are never negative.
	}
}

// watch sends the run's downloads, then again each time they change, until
// ctx ends. Changes made while send blocks are folded into the next message.
func (d *downloads) watch(ctx context.Context, send func(*s4wave_vm.WasiVmDownloads) error) error {
	// Send each changed snapshot, then wait for the mount's next stats change.
	var sent *s4wave_vm.WasiVmDownloads
	for {
		// Take the wait channel before the snapshot so no change is missed.
		var waitCh <-chan struct{}
		if d.mount != nil {
			d.mount.stats.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
				waitCh = getWaitCh()
			})
		}

		// Send the snapshot when it changed.
		if next := d.snapshot(); !next.EqualVT(sent) {
			if err := send(next); err != nil {
				return err
			}
			sent = next
		}

		// Wait for a change or the end of the watch.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-waitCh:
		}
	}
}

// vmDownloads serves the downloads of one VM on each of its resources. A
// viewer that attaches before the VM runs waits for it.
type vmDownloads struct {
	consoles  *consoleTable
	objectKey string
}

// WatchDownloads streams the downloads of the running VM's root filesystem
// until the run ends or the viewer leaves.
func (v *vmDownloads) WatchDownloads(_ *s4wave_vm.WatchWasiVmDownloadsRequest, strm s4wave_vm.SRPCWasiVmDownloadService_WatchDownloadsStream) error {
	// Wait for the VM to run.
	ctx := strm.Context()
	c, err := v.consoles.wait(ctx, v.objectKey)
	if err != nil {
		return err
	}

	// Stream the running console's root filesystem downloads.
	return c.watchDownloads(ctx, strm.Send)
}

// _ is a type assertion
var _ s4wave_vm.SRPCWasiVmDownloadServiceServer = (*vmDownloads)(nil)
