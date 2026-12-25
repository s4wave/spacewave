package unixfs_world_testbed

import (
	"errors"
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/sirupsen/logrus"
)

// TestEntryOpsKeepNonEmptyDirectory verifies that RemoveEntry and RenameEntry,
// which every mount serves rmdir and rename with, never delete a directory that
// has entries.
func TestEntryOpsKeepNonEmptyDirectory(t *testing.T) {
	// Open an empty World filesystem.
	ctx, now := t.Context(), time.Unix(1700000000, 0)
	htb, err := hydra_testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(htb.Release)
	root, _, err := BuildTestbed(htb, objKey, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Release)

	// Store a directory with a file, an empty directory and a source directory.
	dirs := []string{"empty", "full", "moved"}
	if err := root.Mknod(ctx, true, dirs, unixfs.NewFSCursorNodeType_Dir(), 0o755, now); err != nil {
		t.Fatal(err)
	}
	full, err := root.Lookup(ctx, "full")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(full.Release)
	if err := full.Mknod(ctx, true, []string{"file"}, unixfs.NewFSCursorNodeType_File(), 0o644, now); err != nil {
		t.Fatal(err)
	}

	// Neither removes the directory with a file.
	if err := root.RemoveEntry(ctx, "full", now); !errors.Is(err, unixfs_errors.ErrNotEmpty) {
		t.Fatalf("remove full: %v", err)
	}
	if err := root.RenameEntry(ctx, "moved", root, "full", now); !errors.Is(err, unixfs_errors.ErrNotEmpty) {
		t.Fatalf("rename over full: %v", err)
	}
	if err := root.RemoveEntry(ctx, "missing", now); !errors.Is(err, unixfs_errors.ErrNotExist) {
		t.Fatalf("remove missing: %v", err)
	}

	// Renaming it to itself changes nothing, through any handle of its parent. A
	// missing entry still has no name to keep.
	same, err := root.Clone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(same.Release)
	for _, dest := range []*unixfs.FSHandle{root, same} {
		if err := root.RenameEntry(ctx, "full", dest, "full", now); err != nil {
			t.Fatalf("rename full to itself: %v", err)
		}
		if err := root.RenameEntry(ctx, "missing", dest, "missing", now); !errors.Is(err, unixfs_errors.ErrNotExist) {
			t.Fatalf("rename missing to itself: %v", err)
		}
	}
	file, err := full.Lookup(ctx, "file")
	if err != nil {
		t.Fatal(err)
	}
	file.Release()

	// Both work once the directory is empty.
	if err := root.RenameEntry(ctx, "moved", root, "empty", now); err != nil {
		t.Fatal(err)
	}
	if err := full.RemoveEntry(ctx, "file", now); err != nil {
		t.Fatal(err)
	}
	if err := root.RemoveEntry(ctx, "full", now); err != nil {
		t.Fatal(err)
	}
	var left []string
	if err := root.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		left = append(left, ent.GetName())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != "empty" {
		t.Fatalf("entries left: %q", left)
	}
}
