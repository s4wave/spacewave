//go:build !js

package device_reclaim

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/fsnotify"
	"github.com/pkg/errors"
)

// ErrWatchEnded is returned when the watch of the hold's directory ends, such
// as when the directory is removed or renamed. The caller must watch again.
var ErrWatchEnded = errors.New("host reclaim hold watch ended")

// WatchHold calls onChange with the hold once the watch is in place, then after
// each change to the hold file, until ctx ends. A hold saved before or during
// the setup is therefore never missed. It returns nil only when ctx ends. After
// any other return the caller no longer hears of changes.
func WatchHold(ctx context.Context, path string, onChange func(HoldState)) error {
	// Watch the parent directory, since each change replaces the file.
	target := filepath.Clean(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Wrap(err, "create host reclaim directory")
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return errors.Wrap(err, "watch host reclaim hold")
	}
	defer watcher.Close()
	if err := watcher.Add(dir); err != nil {
		return errors.Wrap(err, "watch host reclaim hold")
	}

	// Report the current hold, then each change.
	onChange(ReadHold(target))
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-watcher.Events:
			if !ok {
				return ErrWatchEnded
			}
			switch name := filepath.Clean(ev.Name); {
			case name == target:
				onChange(ReadHold(target))
			case name == dir && ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0:
				return ErrWatchEnded
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return ErrWatchEnded
			}
			if !errors.Is(err, fsnotify.ErrEventOverflow) {
				return errors.Wrap(err, "watch host reclaim hold")
			}
			// The dropped events may have named the hold.
			onChange(ReadHold(target))
		}
	}
}
