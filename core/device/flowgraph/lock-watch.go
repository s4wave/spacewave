//go:build !js

package device_flowgraph

import (
	"context"
	"path/filepath"

	"github.com/aperturerobotics/fsnotify"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
)

// watchDesktopLockFile watches the configured desktop host lock file's parent
// directory so creating or removing the lock file wakes reconciliation without
// waiting for a World change.
func (r *Reconciler) watchDesktopLockFile(ctx context.Context) error {
	// Return cleanly when no lock file path is configured.
	lockPath := device_policy.DesktopHostLockFilePath()
	if lockPath == "" {
		return nil
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(filepath.Dir(lockPath)); err != nil {
		return nil
	}

	// Notify reconciliation whenever the lock file is created, modified, or removed.
	target := filepath.Clean(lockPath)
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if filepath.Clean(ev.Name) == target {
				r.notify()
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}

// watchHostReclaimHold watches the per-user host reclaim hold file so reclaim
// and release wake reconciliation immediately without polling.
func (r *Reconciler) watchHostReclaimHold(ctx context.Context) error {
	if r.hostReclaimPath == "" {
		return nil
	}
	if err := device_reclaim.WatchHold(ctx, r.hostReclaimPath, func(device_reclaim.HoldState) {
		r.notify()
	}); err != nil && ctx.Err() == nil {
		return nil
	}
	return nil
}
