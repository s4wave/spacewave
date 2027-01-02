package unixfs_watch

import (
	"context"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// TestFSWatcherRetriesReleasedHandle checks that a handle released before the
// watcher reads it is accessed again at once, as nothing else wakes the watcher.
func TestFSWatcherRetriesReleasedHandle(t *testing.T) {
	// Hand out a released handle first and a live one after it.
	accesses := 0
	access := func(context.Context, func()) (*unixfs.FSHandle, func(), error) {
		handle, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(memfs.New(), ""))
		if err != nil {
			return nil, nil, err
		}
		if accesses++; accesses == 1 {
			handle.Release()
		}
		return handle, handle.Release, nil
	}

	// Watch the root until the callback sees it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	seen := false
	watcher := NewFSWatcher(func(
		context.Context, []string, error, []string, []*unixfs.FSHandle, unixfs.FSCursor, unixfs.FSCursorOps,
	) error {
		seen = true
		cancel()
		return nil
	}, access)
	watcher.SetPath("")
	if err := watcher.Execute(ctx, nil); err != context.Canceled {
		t.Fatal(err)
	}
	if !seen || accesses != 2 {
		t.Fatalf("seen = %v after %d accesses", seen, accesses)
	}
}
