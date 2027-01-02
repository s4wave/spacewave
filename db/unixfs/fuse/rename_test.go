//go:build linux

package fuse

import (
	"strconv"
	"sync"
	"testing"

	"bazil.org/fuse"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/sirupsen/logrus"
)

// TestRenameBesideLookups renames an entry while the kernel looks up others in
// the same directory, as it does for parallel processes.
func TestRenameBesideLookups(t *testing.T) {
	// Open a directory of files.
	bfs := memfs.New()
	const count = 50
	for i := range count {
		f, err := bfs.Create("file-" + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cursor := unixfs_billy.NewBillyFSCursor(bfs, "")
	defer cursor.Release()
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	root := NewInode(&RootFS{le: logrus.NewEntry(logrus.New())}, nil, handle)
	defer root.releaseRecursive()
	if _, err := root.lookupNodeByName(t.Context(), "file-0", nil); err != nil {
		t.Fatal(err)
	}

	// Look up the other files while the first moves.
	var wg sync.WaitGroup
	for i := 1; i < count; i++ {
		wg.Go(func() {
			if _, err := root.lookupNodeByName(t.Context(), "file-"+strconv.Itoa(i), nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		req := &fuse.RenameRequest{OldName: "file-0", NewName: "moved"}
		if err := root.Rename(t.Context(), req, root); err != nil {
			t.Error(err)
		}
	})
	wg.Wait()

	// The moved inode answers to its new name.
	if root.children["file-0"] != nil || root.children["moved"] == nil || len(root.children) != count {
		t.Fatalf("cached %d children after the rename", len(root.children))
	}
}
