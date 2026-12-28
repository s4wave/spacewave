package unixfs_tar

import (
	"context"
	"io"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TarFSCursor implements unixfs.FSCursor backed by a parsed tar archive.
type TarFSCursor struct {
	isReleased atomic.Bool
	node       *tarNode
}

// NewTarFSCursor creates a read-only FSCursor from a tar archive.
// The ReaderAt must remain valid for the lifetime of the cursor.
// size is the total byte length of the tar data.
func NewTarFSCursor(ra io.ReaderAt, size int64) (*TarFSCursor, error) {
	root, err := parseTar(ra, size)
	if err != nil {
		return nil, err
	}
	return &TarFSCursor{node: root}, nil
}

// NewTarFSCursorFromReader reads the entire tar into memory, then
// creates a cursor backed by the in-memory buffer.
func NewTarFSCursorFromReader(r io.Reader) (*TarFSCursor, error) {
	root, _, err := parseTarFromReader(r)
	if err != nil {
		return nil, err
	}
	return &TarFSCursor{node: root}, nil
}

// newTarFSCursorFromNode wraps an existing tarNode.
func newTarFSCursorFromNode(node *tarNode) *TarFSCursor {
	return &TarFSCursor{node: node}
}

// CheckReleased checks if the cursor is released.
func (c *TarFSCursor) CheckReleased() bool {
	return c.isReleased.Load()
}

// GetProxyCursor returns nil, nil (no proxy needed for immutable data).
func (c *TarFSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return nil, nil
}

// AddChangeCb is a no-op (immutable archive never changes).
func (c *TarFSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {}

// GetCursorOps returns the FSCursorOps for this cursor.
func (c *TarFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	return newTarFSCursorOps(c), nil
}

// Release releases the cursor.
func (c *TarFSCursor) Release() {
	c.isReleased.Store(true)
}

// tarDirent implements unixfs.FSCursorDirent for tar entries.
type tarDirent struct {
	name   string
	isDir  bool
	isLink bool
}

// GetName returns the name of the directory entry.
func (d *tarDirent) GetName() string {
	return d.name
}

// GetIsDirectory returns if the node is a directory.
func (d *tarDirent) GetIsDirectory() bool {
	return d.isDir
}

// GetIsFile returns if the node is a regular file.
func (d *tarDirent) GetIsFile() bool {
	return !d.isDir && !d.isLink
}

// GetIsSymlink returns if the node is a symlink.
func (d *tarDirent) GetIsSymlink() bool {
	return d.isLink
}

// _ is a type assertion
var _ unixfs.FSCursorDirent = (*tarDirent)(nil)

// _ is a type assertion
var _ unixfs.FSCursor = (*TarFSCursor)(nil)
