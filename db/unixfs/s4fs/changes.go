package unixfs_s4fs

import (
	"context"
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// maxSnapshotTries bounds how often a request repeats its reads because the
// tree changed during them.
const maxSnapshotTries = 8

// changes counts changes of the served tree in an epoch the kernel reads from
// shared memory. S4FSFreshness.tla models it: a request registers a callback on
// the served root before it reads, and the callback raises the epoch before any
// request can read the new root. While the epoch stands, everything the kernel
// validated still holds, so an unchanged tree costs the kernel no requests.
type changes struct {
	// root is the mounted root.
	root *unixfs.FSHandle
	// mtx guards the fields below. No cursor is called while it is held,
	// because cursors call back with their own locks held.
	mtx sync.Mutex
	// word is the epoch, in the shared ring once a kernel maps it.
	word *uint64
	// armed is the root cursor that calls back, or nil when the next request has
	// to register.
	armed unixfs.FSCursor
	// closed stops arming and tells any armed callback to unregister on the next
	// change of the borrowed root cursor.
	closed bool
}

// newChanges returns the change count of the tree at root.
func newChanges(root *unixfs.FSHandle) *changes {
	return &changes{root: root, word: new(uint64(1))}
}

// arm registers the change callback on the served root unless it is already
// registered, and returns the epoch.
func (c *changes) arm(ctx context.Context) (uint64, error) {
	// Return at once while the callback is registered or the server is closed.
	c.mtx.Lock()
	epoch, armed, closed := atomic.LoadUint64(c.word), c.armed != nil, c.closed
	c.mtx.Unlock()
	if armed || closed {
		return epoch, nil
	}

	// Register it on the current root cursor.
	err := c.root.AccessOps(ctx, func(cursor unixfs.FSCursor, _ unixfs.FSCursorOps) error {
		// The callback runs at once when the cursor was released meanwhile.
		released := false
		cursor.AddChangeCb(func(ch *unixfs.FSCursorChange) bool {
			// Drop the subscription once closed; otherwise raise the epoch while the
			// cursor still holds back readers.
			c.mtx.Lock()
			defer c.mtx.Unlock()
			if c.closed {
				if c.armed == cursor {
					c.armed = nil
				}
				return false
			}
			atomic.AddUint64(c.word, 1)
			if ch != nil && !ch.Released {
				return true
			}
			released = true
			if c.armed == cursor {
				c.armed = nil
			}
			return false
		})

		// Count it as registered unless it already ran or the server closed.
		c.mtx.Lock()
		defer c.mtx.Unlock()
		if c.closed {
			epoch = atomic.LoadUint64(c.word)
			return nil
		}
		if released {
			return unixfs_errors.ErrReleased
		}
		c.armed, epoch = cursor, atomic.LoadUint64(c.word)
		return nil
	})
	return epoch, err
}

// close stops arming new callbacks and lets any armed callback unregister on
// the next change of the borrowed root cursor.
func (c *changes) close() {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.closed = true
	c.armed = nil
}

// current returns the epoch.
func (c *changes) current() uint64 {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return atomic.LoadUint64(c.word)
}

// snapshot runs read until the tree does not change during it, so everything it
// read belongs to one revision. read receives the epoch. When the tree keeps
// changing, snapshot returns the last result with stable false, and the caller
// reports no versions.
func (c *changes) snapshot(ctx context.Context, read func(epoch uint64) error) (stable bool, err error) {
	for range maxSnapshotTries {
		var epoch uint64
		if epoch, err = c.arm(ctx); err != nil {
			return false, err
		}
		if err = read(epoch); c.current() == epoch {
			return true, err
		}
		if ctx.Err() != nil {
			return false, err
		}
	}
	return false, err
}

// nodeRefOps is implemented by cursor operations on content addressed nodes. A
// directory's reference covers its whole subtree.
type nodeRefOps interface {
	// GetNodeRef returns the node's block reference, or nil before the node is
	// written.
	GetNodeRef() *block.BlockRef
}

// nodeVersion returns the version of the node at h: the first eight bytes of its
// content hash, which two different contents share with probability 2^-64. A
// node without one takes its version from the epoch, so any change of the tree
// changes it.
func nodeVersion(ctx context.Context, h *unixfs.FSHandle, epoch uint64) (uint64, error) {
	version := epoch | 1<<63
	err := h.AccessOps(ctx, func(_ unixfs.FSCursor, ops unixfs.FSCursorOps) error {
		// Use the content hash when the node has one.
		node, ok := ops.(nodeRefOps)
		if !ok {
			return nil
		}
		ref := node.GetNodeRef()
		if ops.CheckReleased() {
			return unixfs_errors.ErrReleased
		}
		if sum := ref.GetHash().GetHash(); len(sum) >= 8 {
			version = max(binary.LittleEndian.Uint64(sum), 1)
		}
		return nil
	})
	return version, err
}
