package unixfs_billy_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TestLookupPinsReleaseWithTree checks that the directories path lookups pin
// are released with the tree's last caller handle, including past the pin
// limit, so releasing every caller handle still releases the root cursor.
func TestLookupPinsReleaseWithTree(t *testing.T) {
	// Lay out more directories than the tree pins.
	ctx := context.Background()
	mfs := memfs.New()
	const dirs = 300
	for i := range dirs {
		if err := mfs.MkdirAll(fmt.Sprintf("d%03d/sub", i), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cursor := unixfs_billy.NewBillyFSCursor(mfs, "")
	root, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}

	// Look up a hit and a miss under each directory, releasing each result.
	for i := range dirs {
		for _, p := range []string{fmt.Sprintf("d%03d/sub", i), fmt.Sprintf("d%03d/sub/nosuch", i)} {
			h, _, err := root.LookupPath(ctx, p)
			if err != nil && !errors.Is(err, unixfs_errors.ErrNotExist) {
				t.Fatalf("lookup %s: %v", p, err)
			}
			if h != nil {
				h.Release()
			}
		}
	}

	// A child handle outlives the root handle and keeps the tree open.
	child, _, err := root.LookupPath(ctx, "d000/sub")
	if err != nil {
		t.Fatal(err)
	}
	root.Release()
	if cursor.CheckReleased() {
		t.Fatal("root cursor released while a child handle is open")
	}

	// Releasing the last caller handle releases the pins and the root.
	child.Release()
	if !cursor.CheckReleased() {
		t.Fatal("root cursor still open after the last caller handle was released")
	}
}

// TestLookupThroughPinnedDirSeesChanges checks that lookups through a pinned
// directory observe entries created, removed and renamed after it was pinned.
func TestLookupThroughPinnedDirSeesChanges(t *testing.T) {
	// Open a tree and pin a/b with a miss beneath it.
	ctx := context.Background()
	mfs := memfs.New()
	if err := mfs.MkdirAll("a/b", 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(mfs, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	bfs := unixfs_billy.NewBillyFilesystem(ctx, root, "/", time.Time{})
	if _, err := bfs.Lstat("a/b/f"); err == nil {
		t.Fatal("a/b/f exists before it was created")
	}

	// A created file appears.
	f, err := bfs.Create("a/b/f")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := bfs.Lstat("a/b/f"); err != nil {
		t.Fatalf("created a/b/f not found: %v", err)
	}

	// A renamed file moves.
	if err := bfs.Rename("a/b/f", "a/b/g"); err != nil {
		t.Fatal(err)
	}
	if _, err := bfs.Lstat("a/b/f"); err == nil {
		t.Fatal("a/b/f still found after rename")
	}
	if _, err := bfs.Lstat("a/b/g"); err != nil {
		t.Fatalf("renamed a/b/g not found: %v", err)
	}

	// A removed directory and its entries disappear, and a new one under the
	// same name starts empty.
	if err := bfs.Remove("a/b/g"); err != nil {
		t.Fatal(err)
	}
	if err := bfs.Remove("a/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := bfs.Lstat("a/b"); err == nil {
		t.Fatal("a/b still found after removal")
	}
	if err := bfs.MkdirAll("a/b", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := bfs.Lstat("a/b/g"); err == nil {
		t.Fatal("a/b/g found in the recreated a/b")
	}
}

// statCountFS counts the Lstat and Stat calls per path.
type statCountFS struct {
	billy.Filesystem
	mtx   sync.Mutex
	stats map[string]int
}

// count records one stat of p.
func (c *statCountFS) count(p string) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.stats[path.Clean(p)]++
}

// get returns the stats of p so far.
func (c *statCountFS) get(p string) int {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.stats[p]
}

// Lstat counts and stats p.
func (c *statCountFS) Lstat(p string) (os.FileInfo, error) {
	c.count(p)
	return c.Filesystem.Lstat(p)
}

// Stat counts and stats p.
func (c *statCountFS) Stat(p string) (os.FileInfo, error) {
	c.count(p)
	return c.Filesystem.Stat(p)
}

// TestLstatMissReusesItsDirectory checks that repeated misses in one directory
// resolve the directory once: the lookup of the final name pins the directory
// it looked through, not only the directories above it.
func TestLstatMissReusesItsDirectory(t *testing.T) {
	// Open a tree over a counting filesystem and miss in a/b once.
	ctx := context.Background()
	mfs := &statCountFS{Filesystem: memfs.New(), stats: make(map[string]int)}
	if err := mfs.MkdirAll("a/b", 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := unixfs.NewFSHandle(unixfs_billy.NewBillyFSCursor(mfs, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	bfs := unixfs_billy.NewBillyFilesystem(ctx, root, "/", time.Time{})
	if _, err := bfs.Lstat("a/b/nosuch"); err == nil {
		t.Fatal("a/b/nosuch exists")
	}

	// Further misses do not resolve a/b again.
	before := mfs.get("a/b")
	for range 10 {
		if _, err := bfs.Lstat("a/b/nosuch"); err == nil {
			t.Fatal("a/b/nosuch exists")
		}
	}
	if n := mfs.get("a/b") - before; n != 0 {
		t.Fatalf("10 misses in a/b resolved a/b %d more times; want 0", n)
	}
}
