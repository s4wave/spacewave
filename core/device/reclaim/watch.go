//go:build !js

package device_reclaim

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/fsnotify"
)

// WatchHold watches the per-user hold file's parent directory via fsnotify and
// invokes onChange with the freshly read HoldState whenever the hold file is
// created, modified, renamed, or removed.
func WatchHold(ctx context.Context, path string, onChange func(HoldState)) error {
	// Ensure the parent directory exists so fsnotify can watch before first reclaim.
	target := filepath.Clean(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer func() { _ = watcher.Close() }()
	if err := watcher.Add(dir); err != nil {
		return err
	}

	// Forward events affecting the hold file until ctx ends.
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if filepath.Clean(ev.Name) == target && onChange != nil {
				onChange(ReadHold(target))
			}
		case _, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
		}
	}
}
