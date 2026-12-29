//go:build !windows && !js

package unixfs_sync

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	billy_util "github.com/go-git/go-billy/v6/util"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// TestSyncReadOnlyDirectoriesPostOrder verifies that SyncWithOptions restores
// read-only directories (0o555, os.ModeDir|0o500) along with all files inside them,
// applies the read-only mode bits deepest-first after children are written,
// and succeeds cleanly when re-syncing over an already read-only destination.
func TestSyncReadOnlyDirectoriesPostOrder(t *testing.T) {
	// Populate a UnixFS tree containing nested read-only directories with files.
	ctx, rref, _ := setupTestbed(t)
	bfs := unixfs_billy.NewBillyFS(ctx, rref, "", time.Now())
	if err := bfs.MkdirAll("ro-parent/ro-child", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := billy_util.WriteFile(bfs, "ro-parent/a.txt", []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := billy_util.WriteFile(bfs, "ro-parent/ro-child/b.txt", []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bfs.Chmod("ro-parent/ro-child", os.ModeDir|0o500); err != nil {
		t.Fatal(err)
	}
	if err := bfs.Chmod("ro-parent", os.ModeDir|0o555); err != nil {
		t.Fatal(err)
	}

	// Sync to a real disk directory using DeleteMode_AFTER so both write and
	// delete passes run before read-only directory modes are tightened.
	outDir := t.TempDir()
	parentPath := filepath.Join(outDir, "ro-parent")
	childPath := filepath.Join(parentPath, "ro-child")
	t.Cleanup(func() {
		_ = os.Chmod(parentPath, 0o700)
		_ = os.Chmod(childPath, 0o700)
	})
	if err := SyncWithOptions(ctx, outDir, rref, DeleteMode_DeleteMode_AFTER, nil, SyncOptions{}); err != nil {
		t.Fatalf("first SyncWithOptions failed: %v", err)
	}

	// Verify restored file contents and exact read-only directory mode bits.
	gotA, err := os.ReadFile(filepath.Join(parentPath, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotA, []byte("alpha")) {
		t.Fatalf("ro-parent/a.txt = %q, want alpha", gotA)
	}
	gotB, err := os.ReadFile(filepath.Join(childPath, "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotB, []byte("beta")) {
		t.Fatalf("ro-parent/ro-child/b.txt = %q, want beta", gotB)
	}
	parentInfo, err := os.Stat(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := parentInfo.Mode().Perm(); got != 0o555 {
		t.Fatalf("ro-parent mode = %#o, want 0555", got)
	}
	childInfo, err := os.Stat(childPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := childInfo.Mode().Perm(); got != 0o500 {
		t.Fatalf("ro-parent/ro-child mode = %#o, want 0500", got)
	}

	// Re-sync over the already read-only destination and confirm modes remain intact.
	if err := SyncWithOptions(ctx, outDir, rref, DeleteMode_DeleteMode_AFTER, nil, SyncOptions{}); err != nil {
		t.Fatalf("second SyncWithOptions over read-only dirs failed: %v", err)
	}
	parentInfo, err = os.Stat(parentPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := parentInfo.Mode().Perm(); got != 0o555 {
		t.Fatalf("ro-parent mode after re-sync = %#o, want 0555", got)
	}
	childInfo, err = os.Stat(childPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := childInfo.Mode().Perm(); got != 0o500 {
		t.Fatalf("ro-parent/ro-child mode after re-sync = %#o, want 0500", got)
	}
}
