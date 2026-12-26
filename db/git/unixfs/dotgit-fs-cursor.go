package unixfs_git

import (
	"context"
	"sync"
	"sync/atomic"

	hydra_git "github.com/s4wave/spacewave/db/git"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// DotGitFSCursor implements unixfs.FSCursor for a materialized .git directory.
type DotGitFSCursor struct {
	isReleased atomic.Bool
	// projection is shared by every cursor of the tree.
	projection *dotGitProjection
	// node is the file or directory the cursor is located at.
	node *dotGitNode
	// isRoot is set on the cursor that owns the projection.
	isRoot bool

	mtx             sync.Mutex
	cbs             unixfs.FSCursorChangeCbSlice
	changeSourceRel func()
	releaseFn       func()
}

// NewDotGitFSCursor creates a new read-only .git directory cursor.
func NewDotGitFSCursor(tx hydra_git.Tx, name string) *DotGitFSCursor {
	return NewDotGitFSCursorWithOptions(tx, name)
}

// NewDotGitFSCursorWithOptions creates a new .git directory cursor.
//
// The cursor serializes its use of tx. Releasing it waits for the active use
// before calling the release function, which may then discard tx.
func NewDotGitFSCursorWithOptions(tx hydra_git.Tx, name string, opts ...DotGitFSCursorOption) *DotGitFSCursor {
	// Create the .git root and apply its cursor options.
	root := newDotGitRootNode()
	root.name = name
	conf := dotGitFSCursorOptions{}
	for _, opt := range opts {
		opt(&conf)
	}

	// Respect the Git transaction read-only mode. A worktree projection is
	// read-only, and adds the worktree index to the layout.
	if tx != nil && tx.GetReadOnly() {
		conf.writable = false
	}
	if conf.worktree != nil {
		conf.writable = false
		root.addIndexNode()

		// Git treats any shallow file as a shallow clone, even an empty one.
		// A failed read keeps the file, which then reports the failure.
		if hashes, err := tx.Shallow(); err == nil && len(hashes) == 0 {
			root.removeNode("shallow")
		}
	}

	// Limit the .git cursor release callback to one invocation.
	releaseFn := conf.releaseFn
	if releaseFn != nil {
		var once atomic.Bool
		baseReleaseFn := releaseFn
		releaseFn = func() {
			if once.CompareAndSwap(false, true) {
				baseReleaseFn()
			}
		}
	}

	// Share staged files between the cursors of a writable tree, and rendered
	// content between those of a read-only tree.
	projection := &dotGitProjection{
		tx:           tx,
		writable:     conf.writable,
		changeSource: conf.changeSource,
		worktree:     conf.worktree,
	}
	if conf.writable {
		projection.writeState = newDotGitWriteState()
	} else {
		projection.cache = newDotGitContentCache()
	}
	c := &DotGitFSCursor{projection: projection, node: root, isRoot: true, releaseFn: releaseFn}

	// Subscribe the .git cursor to repository changes.
	c.attachChangeSource()
	return c
}

// newChild creates a cursor at another node of the same tree.
func (c *DotGitFSCursor) newChild(node *dotGitNode) *DotGitFSCursor {
	child := &DotGitFSCursor{projection: c.projection, node: node}
	child.attachChangeSource()
	return child
}

func (c *DotGitFSCursor) attachChangeSource() {
	// Skip a tree that never changes or is already closed.
	changeSource := c.projection.changeSource
	if changeSource == nil || c.CheckReleased() {
		return
	}

	// Keep the unsubscribe function, unless the change source already released
	// the cursor while it registered.
	rel := changeSource.AddDotGitChangeCb(c.Release)
	c.mtx.Lock()
	released := c.CheckReleased()
	if !released {
		c.changeSourceRel = rel
	}
	c.mtx.Unlock()
	if released {
		rel()
	}
}

// CheckReleased checks if the cursor or its shared projection is released.
func (c *DotGitFSCursor) CheckReleased() bool {
	return c.isReleased.Load() || (c.projection != nil && c.projection.isClosed())
}

// GetProxyCursor returns nil, nil because repository layout nodes do not proxy.
func (c *DotGitFSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return nil, nil
}

// AddChangeCb is a no-op for the initial read-only cursor.
func (c *DotGitFSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	// Ignore an absent .git change callback.
	if cb == nil {
		return
	}

	// Register the .git change callback while the cursor is live.
	var added bool
	c.mtx.Lock()
	if !c.CheckReleased() {
		c.cbs = append(c.cbs, cb)
		added = true
	}
	c.mtx.Unlock()

	// Notify the callback immediately when the .git cursor is already released.
	if !added {
		_ = cb(&unixfs.FSCursorChange{Cursor: c, Released: true})
	}
}

// GetCursorOps returns the FSCursorOps for this cursor.
func (c *DotGitFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return newDotGitFSCursorOps(c), nil
}

// Release releases the cursor.
func (c *DotGitFSCursor) Release() {
	// Prepare the .git cursor callbacks for release outside the lock.
	var (
		cbs             unixfs.FSCursorChangeCbSlice
		changeSourceRel func()
		releaseFn       func()
	)

	// Mark the .git cursor released under its mutex.
	c.mtx.Lock()
	if c.isReleased.Swap(true) {
		c.mtx.Unlock()
		return
	}

	// Detach the .git cursor callbacks and release functions.
	cbs = c.cbs
	c.cbs = nil
	changeSourceRel = c.changeSourceRel
	c.changeSourceRel = nil
	releaseFn = c.releaseFn
	c.releaseFn = nil
	c.mtx.Unlock()

	// Release the .git change subscription and transaction resource.
	if c.isRoot {
		c.projection.close()
	}
	if changeSourceRel != nil {
		changeSourceRel()
	}
	if releaseFn != nil {
		releaseFn()
	}

	// Notify .git cursor callbacks that the cursor was released.
	_ = cbs.CallCbs(&unixfs.FSCursorChange{Cursor: c, Released: true})
}

// _ is a type assertion
var _ unixfs.FSCursor = (*DotGitFSCursor)(nil)
