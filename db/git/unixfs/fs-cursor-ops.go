package unixfs_git

import (
	"context"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// GitFSCursorOps implements unixfs.FSCursorOps for git trees.
type GitFSCursorOps struct {
	isReleased atomic.Bool
	cursor     *GitFSCursor
	storer     storer.EncodedObjectStorer
	tree       *object.Tree      // for directory ops
	entry      *object.TreeEntry // for file/symlink ops
	name       string
	isDir      bool
	isSymlink  bool
}

// newGitFSCursorOps creates ops from a cursor.
func newGitFSCursorOps(c *GitFSCursor) *GitFSCursorOps {
	ops := &GitFSCursorOps{
		cursor: c,
		storer: c.storer,
		tree:   c.tree,
		entry:  c.entry,
		name:   c.name,
	}
	if c.tree != nil {
		ops.isDir = true
	} else if c.entry != nil {
		ops.isSymlink = c.entry.Mode == filemode.Symlink
	}
	return ops
}

// CheckReleased checks if the ops is released.
func (o *GitFSCursorOps) CheckReleased() bool {
	if o == nil {
		return true
	}
	return o.isReleased.Load() || o.cursor.CheckReleased()
}

// GetName returns the name of the node.
func (o *GitFSCursorOps) GetName() string {
	return o.name
}

// GetIsDirectory returns if the node is a directory.
func (o *GitFSCursorOps) GetIsDirectory() bool {
	return o.isDir
}

// GetIsFile returns if the node is a regular file.
func (o *GitFSCursorOps) GetIsFile() bool {
	return !o.isDir && !o.isSymlink
}

// GetIsSymlink returns if the node is a symlink.
func (o *GitFSCursorOps) GetIsSymlink() bool {
	return o.isSymlink
}

// GetPermissions returns the file mode permissions.
func (o *GitFSCursorOps) GetPermissions(ctx context.Context) (fs.FileMode, error) {
	// Require a live Git cursor before reading permissions.
	if o.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}

	// Use directory permissions for the Git tree root.
	if o.entry == nil {
		// root directory
		return 0o755 | fs.ModeDir, nil
	}

	// Convert the Git entry mode to filesystem permissions.
	m, err := o.entry.Mode.ToOSFileMode()
	if err != nil {
		return 0, err
	}
	return m, nil
}

// SetPermissions returns ErrReadOnly.
func (o *GitFSCursorOps) SetPermissions(ctx context.Context, permissions fs.FileMode, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// GetSize returns the size of the node in bytes.
func (o *GitFSCursorOps) GetSize(ctx context.Context) (uint64, error) {
	// Require a live Git cursor before reading its size.
	if o.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}

	// Treat Git directories and missing entries as empty content.
	if o.isDir {
		return 0, nil
	}
	if o.entry == nil {
		return 0, nil
	}

	// Load the Git blob to read its stored size.
	o.cursor.mtx.Lock()
	defer o.cursor.mtx.Unlock()
	blob, err := object.GetBlob(o.storer, o.entry.Hash)
	if err != nil {
		return 0, err
	}
	return uint64(blob.Size), nil //nolint:gosec
}

// GetModTimestamp returns the modification timestamp.
// Git trees do not have timestamps, so GetModTimestamp returns zero time.
func (o *GitFSCursorOps) GetModTimestamp(ctx context.Context) (time.Time, error) {
	if o.CheckReleased() {
		return time.Time{}, unixfs_errors.ErrReleased
	}
	return time.Time{}, nil
}

// SetModTimestamp returns ErrReadOnly.
func (o *GitFSCursorOps) SetModTimestamp(ctx context.Context, mtime time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// ReadAt reads from a file node at the given offset.
func (o *GitFSCursorOps) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	// Require a live Git file entry before reading content.
	if o.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}
	if !o.GetIsFile() {
		return 0, unixfs_errors.ErrNotFile
	}
	if o.entry == nil {
		return 0, unixfs_errors.ErrNotFile
	}
	if offset < 0 {
		return 0, unixfs_errors.ErrNegativeOffset
	}

	// Resolve the Git blob for the current file.
	o.cursor.mtx.Lock()
	defer o.cursor.mtx.Unlock()
	blob, err := object.GetBlob(o.storer, o.entry.Hash)
	if err != nil {
		return 0, err
	}

	// Report the end of the Git blob before opening its reader.
	if offset >= blob.Size {
		return 0, io.EOF
	}

	// Open the Git blob reader for the requested range.
	reader, err := blob.Reader()
	if err != nil {
		return 0, err
	}
	defer reader.Close()

	// Move to the offset, reading the bytes before it only from a reader that
	// cannot seek. Reading a file in order would otherwise cost its length
	// squared.
	if seeker, ok := reader.(io.Seeker); ok {
		_, err = seeker.Seek(offset, io.SeekStart)
	} else {
		_, err = io.CopyN(io.Discard, reader, offset)
	}
	if err != nil {
		return 0, err
	}

	// Read the Git file bytes and normalize a short read to EOF.
	n, err := io.ReadFull(reader, data)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return int64(n), err
}

// GetOptimalWriteSize returns 0, ErrReadOnly.
func (o *GitFSCursorOps) GetOptimalWriteSize(ctx context.Context) (int64, error) {
	return 0, unixfs_errors.ErrReadOnly
}

// WriteAt returns ErrReadOnly.
func (o *GitFSCursorOps) WriteAt(ctx context.Context, offset int64, data []byte, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Truncate returns ErrReadOnly.
func (o *GitFSCursorOps) Truncate(ctx context.Context, nsize uint64, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Lookup looks up a child entry in a directory.
func (o *GitFSCursorOps) Lookup(ctx context.Context, name string) (unixfs.FSCursor, error) {
	// Require a live Git directory before looking up an entry.
	if o.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	if !o.isDir {
		return nil, unixfs_errors.ErrNotDirectory
	}

	// Find the named entry in the Git tree.
	o.cursor.mtx.Lock()
	defer o.cursor.mtx.Unlock()
	entry, err := o.tree.FindEntry(name)
	if err != nil {
		return nil, unixfs_errors.ErrNotExist
	}

	// Open a Git cursor for the resolved entry.
	cursor, err := newGitFSCursorFromEntry(o.cursor.mtx, o.storer, entry)
	if err != nil {
		return nil, err
	}
	return cursor, nil
}

// ReaddirAll reads all directory entries.
func (o *GitFSCursorOps) ReaddirAll(ctx context.Context, skip uint64, cb func(ent unixfs.FSCursorDirent) error) error {
	// Require a live Git directory for the listing.
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if !o.isDir {
		return unixfs_errors.ErrNotDirectory
	}

	// Deliver the entries after the skipped ones, none when skip passes the end.
	for _, entry := range o.tree.Entries[min(skip, uint64(len(o.tree.Entries))):] {
		d := &gitDirent{
			name:      entry.Name,
			isDir:     entry.Mode == filemode.Dir || entry.Mode == filemode.Submodule,
			isSymlink: entry.Mode == filemode.Symlink,
		}
		d.isFile = !d.isDir && !d.isSymlink
		if err := cb(d); err != nil {
			return err
		}
	}
	return nil
}

// Mknod returns ErrReadOnly.
func (o *GitFSCursorOps) Mknod(ctx context.Context, checkExist bool, names []string, nodeType unixfs.FSCursorNodeType, permissions fs.FileMode, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Symlink returns ErrReadOnly.
func (o *GitFSCursorOps) Symlink(ctx context.Context, checkExist bool, name string, target []string, tgtIsAbsolute bool, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Readlink reads a symbolic link's target.
// If name is empty, reads the link at the cursor position.
func (o *GitFSCursorOps) Readlink(ctx context.Context, name string) ([]string, bool, error) {
	// Require a live Git cursor before resolving a symlink.
	if o.CheckReleased() {
		return nil, false, unixfs_errors.ErrReleased
	}

	// Resolve the symlink entry at this cursor or in its directory.
	o.cursor.mtx.Lock()
	defer o.cursor.mtx.Unlock()
	var entry *object.TreeEntry
	if name == "" {
		if !o.isSymlink {
			return nil, false, unixfs_errors.ErrNotSymlink
		}
		entry = o.entry
	} else {
		if !o.isDir {
			return nil, false, unixfs_errors.ErrNotDirectory
		}
		e, err := o.tree.FindEntry(name)
		if err != nil {
			return nil, false, unixfs_errors.ErrNotExist
		}
		if e.Mode != filemode.Symlink {
			return nil, false, unixfs_errors.ErrNotSymlink
		}
		entry = e
	}

	// Load the Git blob containing the symlink target.
	blob, err := object.GetBlob(o.storer, entry.Hash)
	if err != nil {
		return nil, false, err
	}

	// Open the Git symlink content reader.
	reader, err := blob.Reader()
	if err != nil {
		return nil, false, err
	}
	defer reader.Close()

	// Read the complete Git symlink target.
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, false, err
	}

	// Split the Git symlink target and retain its absolute-path flag.
	target := string(data)
	isAbsolute := path.IsAbs(target)
	target = strings.TrimPrefix(target, "/")
	parts := strings.Split(target, "/")
	return parts, isAbsolute, nil
}

// CopyTo returns false, nil (not implemented).
func (o *GitFSCursorOps) CopyTo(ctx context.Context, tgtDir unixfs.FSCursorOps, tgtName string, ts time.Time) (bool, error) {
	return false, nil
}

// CopyFrom returns false, nil (not implemented).
func (o *GitFSCursorOps) CopyFrom(ctx context.Context, name string, srcCursorOps unixfs.FSCursorOps, ts time.Time) (bool, error) {
	return false, nil
}

// MoveTo returns false, ErrReadOnly.
func (o *GitFSCursorOps) MoveTo(ctx context.Context, tgtCursorOps unixfs.FSCursorOps, tgtName string, ts time.Time) (bool, error) {
	return false, unixfs_errors.ErrReadOnly
}

// MoveFrom returns false, ErrReadOnly.
func (o *GitFSCursorOps) MoveFrom(ctx context.Context, name string, srcCursorOps unixfs.FSCursorOps, ts time.Time) (bool, error) {
	return false, unixfs_errors.ErrReadOnly
}

// Remove returns ErrReadOnly.
func (o *GitFSCursorOps) Remove(ctx context.Context, names []string, ts time.Time) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// MknodWithContent returns ErrReadOnly.
func (o *GitFSCursorOps) MknodWithContent(
	ctx context.Context,
	name string,
	nodeType unixfs.FSCursorNodeType,
	dataLen int64,
	rdr io.Reader,
	permissions fs.FileMode,
	ts time.Time,
) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// _ is a type assertion
var _ unixfs.FSCursorOps = (*GitFSCursorOps)(nil)
