package git_testbed

import (
	"context"
	"os"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_fuse "github.com/s4wave/spacewave/db/unixfs/fuse"
	git_repofs "github.com/s4wave/spacewave/sdk/git/repofs"
)

// MountDotGit mounts the projected .git directory of the worktree at path until
// the test ends. It skips the test on a host without FUSE.
func (tb *Testbed) MountDotGit(t testing.TB, path string) {
	t.Helper()
	tb.MountCursor(t, path, git_repofs.NewWorktreeFSCursor(tb.Context, tb.WS, WorktreeKey))
}

// MountCursor mounts cursor at path until the test ends and then releases it.
// It skips the test on a host without FUSE.
func (tb *Testbed) MountCursor(t testing.TB, path string, cursor unixfs.FSCursor) {
	// Require a kernel FUSE device.
	t.Helper()
	if _, err := os.Stat("/dev/fuse"); err != nil {
		cursor.Release()
		t.Skip("no /dev/fuse")
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}

	// Mount the cursor. It rejects writes itself, and its tree changes, so the
	// kernel must not cache it as an unchanging tree.
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	mount, err := unixfs_fuse.Mount(context.Background(), tb.Logger, path, handle, false, false, nil)
	if err != nil {
		handle.Release()
		t.Fatal(err)
	}

	// Serve requests until the test ends.
	served := make(chan error, 1)
	go func() { served <- mount.Serve() }()
	t.Cleanup(func() {
		// Unmount and wait for the server to stop.
		if err := unixfs_fuse.Unmount(path); err != nil {
			t.Errorf("unmount %s: %v", path, err)
		}
		if err := <-served; err != nil {
			t.Errorf("serve %s: %v", path, err)
		}

		// Release the connection before the tree it served.
		mount.Close()
		handle.Release()
	})
}
