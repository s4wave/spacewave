package unixfs_iofs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// FSCursorOps implements the filesystem ops.
type FSCursorOps struct {
	// FSCursorNodeType contains the node type.
	unixfs.FSCursorNodeType
	// isReleased is an atomic boolean indicating release status.
	isReleased atomic.Bool
	// cursor is the fs cursor.
	cursor *FSCursor
	// fs is the root of the filesystem.
	// Lookups should use the path.
	fs fs.FS
	// path is the path to this node.
	path string
	// fileInfo is the information at the path.
	fileInfo fs.FileInfo
}

// newFSCursorOps constructs a new FSCursorOps.
func newFSCursorOps(fsCursor *FSCursor, ifs fs.FS) (*FSCursorOps, error) {
	// Load the metadata at the FSCursor path.
	fpath := fsCursor.buildPathString()
	var fileInfo fs.FileInfo
	var err error
	if fsCursor.links != nil {
		fileInfo, err = fsCursor.links.Lstat(fpath)
	} else {
		fileInfo, err = fs.Stat(ifs, fpath)
	}
	if err != nil {
		return nil, err
	}

	// Determine the UnixFS node type from the file mode.
	ntype, err := unixfs.FileModeToNodeType(fileInfo.Mode())
	if err != nil {
		return nil, err
	}

	return &FSCursorOps{
		FSCursorNodeType: ntype,
		cursor:           fsCursor,
		fs:               ifs,
		path:             fpath,
		fileInfo:         fileInfo,
	}, nil
}

// CheckReleased checks if the ops is released without locking anything.
func (f *FSCursorOps) CheckReleased() bool {
	if f == nil {
		return true
	}
	return f.isReleased.Load()
}

// GetName returns the name of the inode (if applicable).
// i.e. directory name, filename.
func (f *FSCursorOps) GetName() string {
	return f.cursor.name
}

// GetSize returns the size of the inode (in bytes).
// Usually applicable only if the inode is a FILE.
func (f *FSCursorOps) GetSize(ctx context.Context) (uint64, error) {
	if f.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}
	return uint64(f.fileInfo.Size()), nil //nolint:gosec
}

// GetModTimestamp returns the modification timestamp.
func (f *FSCursorOps) GetModTimestamp(ctx context.Context) (time.Time, error) {
	if f.CheckReleased() {
		return time.Time{}, unixfs_errors.ErrReleased
	}
	return f.fileInfo.ModTime(), nil
}

// SetModTimestamp updates the modification timestamp of the node.
func (f *FSCursorOps) SetModTimestamp(ctx context.Context, mtime time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// GetPermissions returns the permissions bits of the file mode.
// The file mode portion of the value is ignored.
func (f *FSCursorOps) GetPermissions(ctx context.Context) (fs.FileMode, error) {
	if f.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}
	return f.fileInfo.Mode().Perm(), nil
}

// SetPermissions sets the permissions bits of the file mode.
// The file mode portion of the value is ignored.
func (f *FSCursorOps) SetPermissions(ctx context.Context, fm fs.FileMode, ts time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// ReadAt reads from an offset inside a file node.
func (f *FSCursorOps) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	// Require a live file cursor before opening its contents.
	if f.CheckReleased() {
		return 0, unixfs_errors.ErrReleased
	}
	if !f.GetIsFile() {
		return 0, unixfs_errors.ErrNotFile
	}

	// Open the cursor file for this read and close it on return.
	ff, err := f.fs.Open(f.path)
	if err != nil {
		return 0, err
	}
	defer ff.Close()

	// Use the file offset API available on the underlying file.
	switch f := ff.(type) {
	case io.ReaderAt:
		rn, err := f.ReadAt(data, offset)
		return int64(rn), err
	case io.Seeker:
		if offset != 0 {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				return 0, err
			}
		}
	default:
		if offset < 0 {
			return 0, errors.New("fs.FS: FSCursorOps: negative offset")
		}
		if offset > 0 {
			if _, err := io.CopyN(io.Discard, ff, offset); err != nil {
				return 0, err
			}
		}
	}

	// read from the current location in the file handle
	rn, err := io.ReadAtLeast(ff, data, len(data))
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return int64(rn), err
}

// GetOptimalWriteSize returns the best write size to use for the Write call.
// May return zero to indicate no known optimal size.
func (f *FSCursorOps) GetOptimalWriteSize(ctx context.Context) (int64, error) {
	return 0, nil
}

// WriteAt writes to a location within a File node synchronously.
func (f *FSCursorOps) WriteAt(ctx context.Context, offset int64, data []byte, ts time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Truncate shrinks or extends a file to the specified size.
func (f *FSCursorOps) Truncate(ctx context.Context, nsize uint64, ts time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Lookup looks up a child entry in a directory.
// Returns ErrNotExist if the child entry was not found.
// Returns ErrReleased if the reference has been released.
// Creates a new FSCursor at the new location.
//
// The directory is read live from the fs.FS on every call: a cursor may be
// held (pinned) across changes to the underlying filesystem, so it keeps no
// snapshot of its entries.
func (f *FSCursorOps) Lookup(ctx context.Context, name string) (unixfs.FSCursor, error) {
	// Require a live directory FSCursor before looking up a child.
	if f.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	if !f.GetIsDirectory() {
		return nil, unixfs_errors.ErrNotDirectory
	}

	// Only a single path element names a child of this directory.
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return nil, unixfs_errors.ErrNotExist
	}

	// Stat the child to build its cursor; a missing child is ErrNotExist.
	cursor, err := f.cursor.buildChildCursor(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, unixfs_errors.ErrNotExist
	}
	return cursor, err
}

// ReaddirAll reads all directory entries to a callback.
func (f *FSCursorOps) ReaddirAll(ctx context.Context, skip uint64, cb func(ent unixfs.FSCursorDirent) error) error {
	// Require a live directory FSCursor before reading entries.
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if !f.GetIsDirectory() {
		return unixfs_errors.ErrNotDirectory
	}

	// Read the directory live so a held cursor sees the current entries.
	dirents, err := fs.ReadDir(f.fs, f.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return unixfs_errors.ErrNotExist
		}
		return err
	}

	// Deliver the entries after the skipped ones, none when skip passes the end.
	for _, dirent := range dirents[min(skip, uint64(len(dirents))):] {
		if err := cb(NewFSCursorDirent(dirent)); err != nil {
			return err
		}
	}
	return nil
}

// Mknod creates child entries in a directory.
// inode must be a directory.
// if checkExist, checks if name exists, returns ErrExist if so.
func (f *FSCursorOps) Mknod(
	ctx context.Context,
	checkExist bool,
	names []string,
	nodeType unixfs.FSCursorNodeType,
	permissions fs.FileMode,
	ts time.Time,
) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Symlink creates a symbolic link from a location to a path.
func (f *FSCursorOps) Symlink(ctx context.Context, checkExist bool, name string, target []string, tgtIsAbsolute bool, ts time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// Readlink reads a symbolic link contents.
// If name is empty, reads the link at the cursor position.
// Returns ErrNotSymlink if not a symbolic link.
func (f *FSCursorOps) Readlink(ctx context.Context, name string) ([]string, bool, error) {
	// Require a live cursor before reading a link.
	if f.CheckReleased() {
		return nil, false, unixfs_errors.ErrReleased
	}

	// Read the named child's link at its own cursor.
	if name != "" {
		child, err := f.Lookup(ctx, name)
		if err != nil {
			return nil, false, err
		}
		defer child.Release()
		return child.(*FSCursor).fsCursorOps.Readlink(ctx, "")
	}

	// Split the target without cleaning it, so the link keeps its bytes.
	if f.cursor.links == nil || !f.GetIsSymlink() {
		return nil, false, unixfs_errors.ErrNotSymlink
	}
	target, err := f.cursor.links.ReadLink(f.path)
	if err != nil {
		return nil, false, err
	}
	parts, isAbsolute := unixfs.SplitLinkTarget(target)
	return parts, isAbsolute, nil
}

// CopyTo optimizes copying a dirent inode to another inode.
func (f *FSCursorOps) CopyTo(
	ctx context.Context,
	tgtCursorOps unixfs.FSCursorOps,
	tgtName string,
	ts time.Time,
) (done bool, err error) {
	return false, nil
}

// CopyFrom optimizes copying from another inode.
func (f *FSCursorOps) CopyFrom(ctx context.Context, name string, srcCursorOps unixfs.FSCursorOps, ts time.Time) (done bool, err error) {
	return false, nil
}

// MoveTo moves atomically to another inode using an optimized operation.
// If the src is a directory, the move should be a recursive copy.
// Callers should still check MoveFrom even if MoveTo is not implemented.
//
// In a single operation: overwrite the target fully with the source data,
// and delete the source inode from its parent directory.
//
// Returns false, nil if atomic move to the target is not implemented.
func (f *FSCursorOps) MoveTo(
	ctx context.Context,
	tgtCursorOps unixfs.FSCursorOps,
	tgtName string,
	ts time.Time,
) (done bool, err error) {
	return false, nil
}

// MoveFrom moves atomically from another inode using an optimized operation.
// If the src is a directory, the move should be a recursive copy.
// Callers should still check MoveTo even if MoveFrom is not implemented.
//
// In a single operation: overwrite the inode fully with the target data,
// and delete the target inode from its parent directory.
//
// Returns false, nil if atomic move from the target is not implemented.
func (f *FSCursorOps) MoveFrom(ctx context.Context, name string, tgtCursorOps unixfs.FSCursorOps, ts time.Time) (done bool, err error) {
	return false, nil
}

// Remove deletes entries from a directory.
// Returns ErrReadOnly if read-only.
func (f *FSCursorOps) Remove(ctx context.Context, names []string, ts time.Time) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// release marks the fscursorops as released.
func (f *FSCursorOps) release() {
	f.isReleased.Store(true)
}

// MknodWithContent returns ErrReadOnly.
func (f *FSCursorOps) MknodWithContent(
	ctx context.Context,
	name string,
	nodeType unixfs.FSCursorNodeType,
	dataLen int64,
	rdr io.Reader,
	permissions fs.FileMode,
	ts time.Time,
) error {
	if f.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return unixfs_errors.ErrReadOnly
}

// _ is a type assertion
var _ unixfs.FSCursorOps = (*FSCursorOps)(nil)
