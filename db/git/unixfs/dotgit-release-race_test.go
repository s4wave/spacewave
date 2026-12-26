package unixfs_git

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/s4wave/spacewave/db/unixfs"
)

// TestDotGitChildReportsReleasedWhenRootClosesProjection reproduces the race
// where a change source releases the root DotGitFSCursor (closing the shared
// projection) before releasing a cached child cursor. A concurrent read on the
// child inode must see CheckReleased() == true so FSHandle re-resolves a fresh
// snapshot instead of returning ErrReleased to FUSE.
func TestDotGitChildReportsReleasedWhenRootClosesProjection(t *testing.T) {
	ctx := t.Context()
	st := memory.NewStorage()
	if err := st.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))); err != nil {
		t.Fatal(err)
	}

	var currentRoot atomic.Pointer[DotGitFSCursor]
	var opens atomic.Int32
	getter := unixfs.NewFSCursorGetter(func(context.Context) (unixfs.FSCursor, error) {
		opens.Add(1)
		c := newTestDotGitCursor(t, st)
		currentRoot.Store(c)
		return c, nil
	})

	rootHandle, err := unixfs.NewFSHandle(getter)
	if err != nil {
		t.Fatal(err)
	}
	defer rootHandle.Release()

	// Resolve and cache the child inode for HEAD.
	headHandle, err := rootHandle.Lookup(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	defer headHandle.Release()
	if got := string(readHandleContent(t, ctx, headHandle)); got != "ref: refs/heads/main\n" {
		t.Fatalf("initial HEAD = %q", got)
	}

	// Release ONLY the root cursor, closing the shared projection while the
	// child cursor's own Release has not run yet (mirroring objectWatch
	// notifying the root before descendants).
	firstRoot := currentRoot.Load()
	if firstRoot == nil {
		t.Fatal("expected first root cursor")
	}
	firstRoot.Release()

	// Reading HEAD through the cached child handle must retry and open a fresh
	// snapshot rather than failing with ErrReleased.
	buf := make([]byte, 128)
	n, err := headHandle.ReadAt(ctx, 0, buf)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("ReadAt after root release = %v, want retry on fresh snapshot", err)
	}
	if string(buf[:n]) != "ref: refs/heads/main\n" {
		t.Fatalf("HEAD = %q, want ref: refs/heads/main\\n", string(buf[:n]))
	}
	if opens.Load() < 2 {
		t.Fatalf("opens = %d, want at least 2", opens.Load())
	}
}
