package unixfs_sync

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// TestSyncReplacesDestinationLinks checks that a file or directory synced over a
// destination symlink replaces the link and leaves what it points to alone.
func TestSyncReplacesDestinationLinks(t *testing.T) {
	// Link the destination's entries to files the source does not have.
	out := t.TempDir()
	if err := os.Mkdir(filepath.Join(out, "kept-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "kept"), []byte("kept contents"), 0o644); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"file": "kept", "dir": "kept-dir"} {
		if err := os.Symlink(target, filepath.Join(out, link)); err != nil {
			t.Fatal(err)
		}
	}

	// Sync a regular file and a directory over the links.
	cursor, err := unixfs_iofs.NewFSCursor(fstest.MapFS{
		"file":      {Data: []byte("new"), Mode: 0o644},
		"dir":       {Mode: os.ModeDir | 0o755},
		"dir/child": {Data: []byte("child"), Mode: 0o644},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	src, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Release()
	if err := Sync(t.Context(), out, src, DeleteMode_DeleteMode_NONE, nil); err != nil {
		t.Fatal(err)
	}

	// The links are gone and their targets are as they were.
	for name, want := range map[string]string{"kept": "kept contents", "file": "new", "dir/child": "child"} {
		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"file", "dir"} {
		info, err := os.Lstat(filepath.Join(out, name))
		if err != nil || info.Mode().Type() == os.ModeSymlink {
			t.Errorf("%s is still a link: %v, %v", name, info, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(out, "kept-dir")); err != nil || len(entries) != 0 {
		t.Errorf("kept-dir = %v, %v, want it empty", entries, err)
	}
}
