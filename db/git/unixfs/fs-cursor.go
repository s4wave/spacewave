// Package unixfs_git implements a git-backed FSCursor.
package unixfs_git

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// GitFSCursor implements unixfs.FSCursor backed by a go-git tree.
type GitFSCursor struct {
	isReleased atomic.Bool
	// mtx serializes use of storer and the trees read from it. Every cursor
	// under one root shares it: a Git store and a tree's name index are not
	// safe for concurrent use, while an FSHandle serves concurrent requests.
	mtx    *sync.Mutex
	storer storer.EncodedObjectStorer
	tree   *object.Tree      // current directory tree (nil for files/symlinks)
	entry  *object.TreeEntry // tree entry for this node (nil for root)
	name   string
}

// NewGitFSCursor creates a new git-backed FSCursor for a directory.
// storer is the object storer for resolving hashes to objects.
// tree is the git tree object for this directory.
// name is the directory name (empty string for root).
// The cursor serializes its use of storer, which the caller must not use
// elsewhere until the cursor is released.
func NewGitFSCursor(storer storer.EncodedObjectStorer, tree *object.Tree, name string) *GitFSCursor {
	return &GitFSCursor{
		mtx:    new(sync.Mutex),
		storer: storer,
		tree:   tree,
		name:   name,
	}
}

// newGitFSCursorFromEntry creates a cursor from a tree entry. The caller holds
// mtx, which guards s.
func newGitFSCursorFromEntry(mtx *sync.Mutex, s storer.EncodedObjectStorer, entry *object.TreeEntry) (*GitFSCursor, error) {
	// Build the cursor of a file or symlink from its entry alone.
	c := &GitFSCursor{
		mtx:    mtx,
		storer: s,
		entry:  entry,
		name:   entry.Name,
	}

	// Load the tree of a directory.
	if entry.Mode == filemode.Dir || entry.Mode == filemode.Submodule {
		tree, err := object.GetTree(s, entry.Hash)
		if err != nil {
			if entry.Mode == filemode.Submodule {
				// submodule tree may not be available,
				// so treat it as an empty dir.
				c.tree = &object.Tree{}
				return c, nil
			}
			return nil, err
		}
		c.tree = tree
	}
	return c, nil
}

// CheckReleased checks if the cursor is released.
func (c *GitFSCursor) CheckReleased() bool {
	return c.isReleased.Load()
}

// GetProxyCursor returns nil, nil (no proxy needed for immutable data).
func (c *GitFSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return nil, nil
}

// AddChangeCb is a no-op (immutable tree never changes).
func (c *GitFSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	// noop
}

// GetCursorOps returns the FSCursorOps for this cursor.
func (c *GitFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return newGitFSCursorOps(c), nil
}

// Release releases the cursor.
func (c *GitFSCursor) Release() {
	c.isReleased.Store(true)
}

// gitDirent implements unixfs.FSCursorDirent for git tree entries.
type gitDirent struct {
	name      string
	isDir     bool
	isFile    bool
	isSymlink bool
}

// GetName returns the name of the directory entry.
func (d *gitDirent) GetName() string {
	return d.name
}

// GetIsDirectory returns if the node is a directory.
func (d *gitDirent) GetIsDirectory() bool {
	return d.isDir
}

// GetIsFile returns if the node is a regular file.
func (d *gitDirent) GetIsFile() bool {
	return d.isFile
}

// GetIsSymlink returns if the node is a symlink.
func (d *gitDirent) GetIsSymlink() bool {
	return d.isSymlink
}

// _ is a type assertion
var _ unixfs.FSCursorDirent = (*gitDirent)(nil)

// _ is a type assertion
var _ unixfs.FSCursor = (*GitFSCursor)(nil)
