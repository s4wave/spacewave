package unixfs_overlay

import (
	"context"
	"path"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// OverlayFSCursor composes a read-only lower cursor with a writable upper cursor.
type OverlayFSCursor struct {
	released atomic.Bool
	state    *overlayFSState
	parent   *OverlayFSCursor
	name     string
	// path is the slash separated path from the overlay root, "" at the root.
	path string
	// mark is the path change generation the cursor's layers were resolved at.
	mark  unixfs.PathChangeMark
	lower unixfs.FSCursor
	upper unixfs.FSCursor
}

// overlayFSState is shared by the cursors of one overlay tree.
type overlayFSState struct {
	// mtx serializes overlay lookups and mutations.
	mtx sync.Mutex
	// changes records the overlay paths removed, renamed, created or copied
	// up. A cursor resolved before a change at its path or an ancestor caches
	// layers that may no longer describe the entry, so it reports released and
	// its inode looks it up again. Recorded only while mtx is held.
	changes unixfs.PathChanges
}

// NewOverlayFSCursor constructs an overlay cursor from lower and upper root cursors.
func NewOverlayFSCursor(lower, upper unixfs.FSCursor) *OverlayFSCursor {
	return &OverlayFSCursor{
		state: &overlayFSState{},
		lower: lower,
		upper: upper,
	}
}

func newOverlayFSCursor(
	state *overlayFSState,
	parent *OverlayFSCursor,
	name string,
	lower unixfs.FSCursor,
	upper unixfs.FSCursor,
) *OverlayFSCursor {
	// Mark the generation the caller resolved the layers at.
	// caller must hold state.mtx.
	c := &OverlayFSCursor{
		state:  state,
		parent: parent,
		name:   name,
		path:   path.Join(parent.path, name),
		lower:  lower,
		upper:  upper,
	}
	c.mark.Set(state.changes.Gen())
	return c
}

// CheckReleased checks if the fs cursor is currently released. A cursor whose
// entry changed since it was resolved reports released, so the inode holding
// it releases it and looks the entry up again. It does not release itself:
// an operation in flight may still be using its layers. No change replaces the
// layers of the root, and no parent could look it up again.
func (c *OverlayFSCursor) CheckReleased() bool {
	// Check the flag, then the path changes since the layers were resolved.
	if c == nil || c.released.Load() {
		return true
	}
	if c.parent != nil && c.mark.Changed(&c.state.changes, c.path) {
		return true
	}
	if c.lower != nil && c.lower.CheckReleased() {
		return true
	}
	return c.upper != nil && c.upper.CheckReleased()
}

// GetProxyCursor returns nil, nil because overlay cursors do not redirect.
func (c *OverlayFSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return nil, nil
}

// AddChangeCb adds a change callback to detect when the cursor has changed.
func (c *OverlayFSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	if c.CheckReleased() {
		cb(&unixfs.FSCursorChange{Cursor: c, Released: true})
		return
	}
	wrap := func(ch *unixfs.FSCursorChange) bool {
		return cb(&unixfs.FSCursorChange{
			Cursor:   c,
			Released: ch.Released,
			Offset:   ch.Offset,
			Size:     ch.Size,
		})
	}
	if c.lower != nil {
		c.lower.AddChangeCb(wrap)
	}
	if c.upper != nil {
		c.upper.AddChangeCb(wrap)
	}
}

// GetCursorOps returns the FSCursorOps for the overlay cursor.
func (c *OverlayFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	// Require a live overlay cursor before resolving its operations.
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}

	// Hold the overlay lock while selecting cursor operations.
	c.state.mtx.Lock()
	defer c.state.mtx.Unlock()

	// Resolve operations from both the upper and lower cursors.
	upperOps, upperErr := cursorOps(ctx, c.upper)
	if upperErr != nil && !isNotExist(upperErr) {
		return nil, upperErr
	}
	lowerOps, lowerErr := cursorOps(ctx, c.lower)
	if lowerErr != nil && !isNotExist(lowerErr) {
		return nil, lowerErr
	}

	// Prefer matching upper operations or a visible lower node.
	if upperOps != nil {
		if lowerOps != nil && !sameNodeType(upperOps, lowerOps) {
			lowerOps = nil
		}
		return &OverlayFSCursorOps{
			c:        c,
			upperOps: upperOps,
			lowerOps: lowerOps,
			active:   upperOps,
		}, nil
	}
	if lowerOps != nil {
		if hidden, err := c.isHiddenByParentLocked(ctx); err != nil {
			return nil, err
		} else if hidden {
			return nil, unixfs_errors.ErrNotExist
		}
		return &OverlayFSCursorOps{
			c:        c,
			lowerOps: lowerOps,
			active:   lowerOps,
		}, nil
	}
	return nil, unixfs_errors.ErrNotExist
}

// childPath returns the overlay path of the child name of c.
func (c *OverlayFSCursor) childPath(name string) string {
	return path.Join(c.path, name)
}

// Release releases the filesystem cursor.
func (c *OverlayFSCursor) Release() {
	// Release the layer cursors once.
	if c == nil || !c.released.CompareAndSwap(false, true) {
		return
	}
	if c.lower != nil {
		c.lower.Release()
	}
	if c.upper != nil {
		c.upper.Release()
	}
}

// _ is a type assertion
var _ unixfs.FSCursor = (*OverlayFSCursor)(nil)
