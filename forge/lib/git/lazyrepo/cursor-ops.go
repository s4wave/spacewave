package forge_lib_git_lazyrepo

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// FSCursorOps wraps read-mode ops and redirects to allocated writable roots.
type FSCursorOps struct {
	cursor *FSCursor
	base   unixfs.FSCursorOps
}

// CheckReleased reports whether the cursor or its read-mode ops are released.
func (o *FSCursorOps) CheckReleased() bool {
	return o == nil || o.cursor.CheckReleased() || o.base.CheckReleased()
}

// GetName returns the name of the cursor's own dirent.
func (o *FSCursorOps) GetName() string {
	return o.base.GetName()
}

// GetIsDirectory reports whether the cursor's dirent is a directory.
func (o *FSCursorOps) GetIsDirectory() bool {
	return o.base.GetIsDirectory()
}

// GetIsFile reports whether the cursor's dirent is a file.
func (o *FSCursorOps) GetIsFile() bool {
	return o.base.GetIsFile()
}

// GetIsSymlink reports whether the cursor's dirent is a symbolic link.
func (o *FSCursorOps) GetIsSymlink() bool {
	return o.base.GetIsSymlink()
}

// GetPermissions returns the permission bits of the cursor's dirent.
func (o *FSCursorOps) GetPermissions(ctx context.Context) (fs.FileMode, error) {
	var out fs.FileMode
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		out, err = ops.GetPermissions(ctx)
		return err
	})
	return out, err
}

// SetPermissions updates the permission bits of the cursor's dirent.
func (o *FSCursorOps) SetPermissions(ctx context.Context, permissions fs.FileMode, ts time.Time) error {
	return o.mutateCurrent(ctx, "set-permissions", func(ops unixfs.FSCursorOps) error {
		return ops.SetPermissions(ctx, permissions, ts)
	})
}

// GetSize returns the size of the cursor's dirent in bytes.
func (o *FSCursorOps) GetSize(ctx context.Context) (uint64, error) {
	var out uint64
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		out, err = ops.GetSize(ctx)
		return err
	})
	return out, err
}

// GetModTimestamp returns the modification time of the cursor's dirent.
func (o *FSCursorOps) GetModTimestamp(ctx context.Context) (time.Time, error) {
	var out time.Time
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		out, err = ops.GetModTimestamp(ctx)
		return err
	})
	return out, err
}

// SetModTimestamp updates the modification time of the cursor's dirent.
func (o *FSCursorOps) SetModTimestamp(ctx context.Context, mtime time.Time) error {
	return o.mutateCurrent(ctx, "set-mod-timestamp", func(ops unixfs.FSCursorOps) error {
		return ops.SetModTimestamp(ctx, mtime)
	})
}

// ReadAt reads from offset into data on the cursor's file.
func (o *FSCursorOps) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	var out int64
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		out, err = ops.ReadAt(ctx, offset, data)
		return err
	})
	return out, err
}

// GetOptimalWriteSize returns the write size that suits the cursor's file.
func (o *FSCursorOps) GetOptimalWriteSize(ctx context.Context) (int64, error) {
	var out int64
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		out, err = ops.GetOptimalWriteSize(ctx)
		return err
	})
	return out, err
}

// WriteAt writes data at offset in the cursor's file.
func (o *FSCursorOps) WriteAt(ctx context.Context, offset int64, data []byte, ts time.Time) error {
	return o.mutateCurrent(ctx, "write-at", func(ops unixfs.FSCursorOps) error {
		return ops.WriteAt(ctx, offset, data, ts)
	})
}

// Truncate resizes the cursor's file to nsize bytes.
func (o *FSCursorOps) Truncate(ctx context.Context, nsize uint64, ts time.Time) error {
	return o.mutateCurrent(ctx, "truncate", func(ops unixfs.FSCursorOps) error {
		return ops.Truncate(ctx, nsize, ts)
	})
}

// Lookup opens the child dirent named name, allocating a writable root on demand.
func (o *FSCursorOps) Lookup(ctx context.Context, name string) (unixfs.FSCursor, error) {
	// Require a live cursor and a valid child name for lookup.
	if o.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	if err := validateDirentName(name); err != nil {
		return nil, err
	}

	// Resolve the child through the allocated writable repository when present.
	if alloc := o.cursor.lookupAllocation(); alloc != nil {
		return o.lookupWritableChild(ctx, alloc, name)
	}

	// Open the read child for lazy allocation on a later mutation.
	baseChild, err := o.base.Lookup(ctx, name)
	if err != nil {
		return nil, err
	}

	return o.cursor.child(name, baseChild), nil
}

// ReaddirAll passes each child dirent after skip to cb.
func (o *FSCursorOps) ReaddirAll(ctx context.Context, skip uint64, cb func(ent unixfs.FSCursorDirent) error) error {
	return o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		return ops.ReaddirAll(ctx, skip, cb)
	})
}

// Mknod creates child dirents named names in the cursor's directory.
func (o *FSCursorOps) Mknod(ctx context.Context, checkExist bool, names []string, nodeType unixfs.FSCursorNodeType, permissions fs.FileMode, ts time.Time) error {
	if err := validateDirentNames(names); err != nil {
		return err
	}
	return o.mutateChildren(ctx, "mknod", names, func(ops unixfs.FSCursorOps) error {
		return ops.Mknod(ctx, checkExist, names, nodeType, permissions, ts)
	})
}

// Symlink creates a symbolic link named name to target in the cursor's directory.
func (o *FSCursorOps) Symlink(ctx context.Context, checkExist bool, name string, target []string, targetIsAbsolute bool, ts time.Time) error {
	if err := validateDirentName(name); err != nil {
		return err
	}
	return o.mutateChildren(ctx, "symlink", []string{name}, func(ops unixfs.FSCursorOps) error {
		return ops.Symlink(ctx, checkExist, name, target, targetIsAbsolute, ts)
	})
}

// Readlink returns the target of the symbolic link named name.
func (o *FSCursorOps) Readlink(ctx context.Context, name string) ([]string, bool, error) {
	var pathNodes []string
	var isAbsolute bool
	err := o.readOps(ctx, func(ops unixfs.FSCursorOps) error {
		var err error
		pathNodes, isAbsolute, err = ops.Readlink(ctx, name)
		return err
	})
	return pathNodes, isAbsolute, err
}

// CopyTo copies the cursor's dirent into tgtDir as tgtName when the target is a lazy cursor.
func (o *FSCursorOps) CopyTo(ctx context.Context, tgtDir unixfs.FSCursorOps, tgtName string, ts time.Time) (bool, error) {
	if err := validateDirentName(tgtName); err != nil {
		return true, err
	}
	tgt, ok := unixfs.UnwrapCursorOps(tgtDir).(*FSCursorOps)
	if !ok {
		return false, nil
	}
	return true, o.copyToLazyTarget(ctx, tgt, tgtName, false, ts)
}

// CopyFrom copies srcCursorOps into the cursor's directory as name when the source is a lazy cursor.
func (o *FSCursorOps) CopyFrom(ctx context.Context, name string, srcCursorOps unixfs.FSCursorOps, ts time.Time) (bool, error) {
	if err := validateDirentName(name); err != nil {
		return true, err
	}
	src, ok := unixfs.UnwrapCursorOps(srcCursorOps).(*FSCursorOps)
	if !ok {
		return false, nil
	}
	return src.CopyTo(ctx, o, name, ts)
}

// MoveTo moves the cursor's dirent into tgtCursorOps as tgtName when the target is a lazy cursor.
func (o *FSCursorOps) MoveTo(ctx context.Context, tgtCursorOps unixfs.FSCursorOps, tgtName string, ts time.Time) (bool, error) {
	// Require a valid destination name for the repository move.
	if err := validateDirentName(tgtName); err != nil {
		return true, err
	}

	// Handle moves to another lazy repository cursor.
	tgt, ok := unixfs.UnwrapCursorOps(tgtCursorOps).(*FSCursorOps)
	if !ok {
		return false, nil
	}

	// Allocate the source and destination before the move falls back.
	if err := o.allocateLazyMove(ctx, tgt, tgtName); err != nil {
		return true, err
	}

	return false, nil
}

// MoveFrom moves srcCursorOps into the cursor's directory as name when the source is a lazy cursor.
func (o *FSCursorOps) MoveFrom(ctx context.Context, name string, srcCursorOps unixfs.FSCursorOps, ts time.Time) (bool, error) {
	// Require a valid destination name for the repository move.
	if err := validateDirentName(name); err != nil {
		return true, err
	}

	// Handle moves from another lazy repository cursor.
	src, ok := unixfs.UnwrapCursorOps(srcCursorOps).(*FSCursorOps)
	if !ok {
		return false, nil
	}

	// Allocate the source and destination before the move falls back.
	if err := src.allocateLazyMove(ctx, o, name); err != nil {
		return true, err
	}

	return false, nil
}

// Remove deletes the child dirents named names from the cursor's directory.
func (o *FSCursorOps) Remove(ctx context.Context, names []string, ts time.Time) error {
	if err := validateDirentNames(names); err != nil {
		return err
	}
	return o.mutateChildren(ctx, "remove", names, func(ops unixfs.FSCursorOps) error {
		return ops.Remove(ctx, names, ts)
	})
}

// MknodWithContent creates the child dirent named name from the bytes of rdr.
func (o *FSCursorOps) MknodWithContent(
	ctx context.Context,
	name string,
	nodeType unixfs.FSCursorNodeType,
	dataLen int64,
	rdr io.Reader,
	permissions fs.FileMode,
	ts time.Time,
) error {
	if err := validateDirentName(name); err != nil {
		return err
	}
	return o.mutateChildren(ctx, "mknod-with-content", []string{name}, func(ops unixfs.FSCursorOps) error {
		return ops.MknodWithContent(ctx, name, nodeType, dataLen, rdr, permissions, ts)
	})
}

func (o *FSCursorOps) readOps(ctx context.Context, cb func(ops unixfs.FSCursorOps) error) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if alloc := o.cursor.lookupAllocation(); alloc != nil {
		return o.withWritableOps(ctx, alloc, cb)
	}
	return cb(o.base)
}

func (o *FSCursorOps) mutateCurrent(ctx context.Context, operation string, cb func(ops unixfs.FSCursorOps) error) error {
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	alloc, _, err := o.cursor.ensureWritable(ctx, operation, o.cursor.path)
	if err != nil {
		return err
	}
	return o.withWritableOps(ctx, alloc, cb)
}

func (o *FSCursorOps) mutateChildren(ctx context.Context, operation string, names []string, cb func(ops unixfs.FSCursorOps) error) error {
	// Require a live cursor before mutating its children.
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}

	// Allocate writable repository roots for the requested children.
	var alloc *allocatedRoot
	for _, name := range names {
		childPath := append(append([]string(nil), o.cursor.path...), name)
		nextAlloc, _, err := o.cursor.ensureWritable(ctx, operation, childPath)
		if err != nil {
			return err
		}
		if alloc == nil {
			alloc = nextAlloc
		}
	}

	// Use the read operations when no child requires allocation.
	if alloc == nil {
		return cb(o.base)
	}

	return o.withWritableOps(ctx, alloc, cb)
}

func (o *FSCursorOps) withWritableOps(ctx context.Context, alloc *allocatedRoot, cb func(ops unixfs.FSCursorOps) error) error {
	handle, err := o.cursor.openWritableHandle(ctx, alloc)
	if err != nil {
		return err
	}
	defer handle.Release()
	return handle.AccessOps(ctx, func(_ unixfs.FSCursor, ops unixfs.FSCursorOps) error {
		return cb(ops)
	})
}

func (o *FSCursorOps) lookupWritableChild(ctx context.Context, alloc *allocatedRoot, name string) (unixfs.FSCursor, error) {
	// Open the writable parent handle for child lookup.
	handle, err := o.cursor.openWritableHandle(ctx, alloc)
	if err != nil {
		return nil, err
	}

	// Open the writable child and release the temporary parent.
	child, err := handle.Lookup(ctx, name)
	handle.Release()
	if err != nil {
		return nil, err
	}

	return unixfs.NewFSHandleCursor(child, true, nil), nil
}

func (o *FSCursorOps) copyToLazyTarget(ctx context.Context, tgt *FSCursorOps, tgtName string, move bool, ts time.Time) error {
	// Allocate the source repository for the copy.
	operation := "copy-to"
	srcAlloc, _, err := o.cursor.ensureWritable(ctx, operation, o.cursor.path)
	if err != nil {
		return err
	}

	// Allocate the destination repository for the copied child.
	tgtPath := append(append([]string(nil), tgt.cursor.path...), tgtName)
	tgtAlloc, _, err := tgt.cursor.ensureWritable(ctx, operation, tgtPath)
	if err != nil {
		return err
	}

	// Open the writable source handle for the copy.
	srcHandle, err := o.cursor.openWritableHandle(ctx, srcAlloc)
	if err != nil {
		return err
	}
	defer srcHandle.Release()

	// Open the writable destination handle for the copy.
	tgtHandle, err := tgt.cursor.openWritableHandle(ctx, tgtAlloc)
	if err != nil {
		return err
	}
	defer tgtHandle.Release()

	return copyHandleToDir(ctx, srcHandle, tgtHandle, tgtName, ts)
}

func (o *FSCursorOps) allocateLazyMove(ctx context.Context, tgt *FSCursorOps, tgtName string) error {
	if _, _, err := o.cursor.ensureWritable(ctx, "move-to", o.cursor.path); err != nil {
		return err
	}
	tgtPath := append(append([]string(nil), tgt.cursor.path...), tgtName)
	_, _, err := tgt.cursor.ensureWritable(ctx, "move-to", tgtPath)
	return err
}

func copyHandleToDir(ctx context.Context, src *unixfs.FSHandle, tgtDir *unixfs.FSHandle, tgtName string, ts time.Time) error {
	// Read the source node type and permissions for the copied entry.
	nt, err := src.GetNodeType(ctx)
	if err != nil {
		return err
	}
	perms, err := src.GetPermissions(ctx)
	if err != nil {
		return err
	}

	// Copy the source entry according to its filesystem node type.
	switch {
	case nt.GetIsFile():
		// Bound the source file size for a streamed copy.
		size, err := src.GetSize(ctx)
		if err != nil {
			return err
		}
		const maxInt64 = uint64(1<<63 - 1)
		if size > maxInt64 {
			return unixfs_errors.ErrInvalidWrite
		}
		return tgtDir.MknodWithContent(ctx, tgtName, nt, int64(size), &fsHandleReader{ctx: ctx, handle: src, size: size}, perms, ts) //nolint:gosec
	case nt.GetIsDirectory():
		// Create the destination directory if it is absent.
		if err := tgtDir.Mknod(ctx, false, []string{tgtName}, nt, perms, ts); err != nil && err != unixfs_errors.ErrExist {
			return err
		}

		// Open the destination directory for recursive copying.
		nextTgtDir, err := tgtDir.Lookup(ctx, tgtName)
		if err != nil {
			return err
		}
		defer nextTgtDir.Release()

		// Copy every source directory entry into the destination.
		return src.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
			// Open the source child for recursive copying.
			child, err := src.Lookup(ctx, ent.GetName())
			if err != nil {
				return err
			}
			defer child.Release()
			return copyHandleToDir(ctx, child, nextTgtDir, ent.GetName(), ts)
		})
	case nt.GetIsSymlink():
		// Read the source symlink target for the destination entry.
		target, isAbs, err := src.Readlink(ctx, "")
		if err != nil {
			return err
		}
		return tgtDir.Symlink(ctx, false, tgtName, target, isAbs, ts)
	default:
		return unixfs_errors.ErrNotFile
	}
}

type fsHandleReader struct {
	ctx    context.Context
	handle *unixfs.FSHandle
	offset int64
	size   uint64
}

// Read fills data from the handle at the recorded offset, stopping at the source size.
func (r *fsHandleReader) Read(data []byte) (int, error) {
	// Stop the file stream at the recorded source size.
	if r.offset >= int64(r.size) { //nolint:gosec
		return 0, io.EOF
	}

	// Limit the read buffer to the remaining source bytes.
	remaining := int64(r.size) - r.offset //nolint:gosec
	if int64(len(data)) > remaining {
		data = data[:remaining]
	}

	// Read source bytes and advance the file stream position.
	n, err := r.handle.ReadAt(r.ctx, r.offset, data)
	r.offset += n

	return int(n), err
}

func validateDirentNames(names []string) error {
	for _, name := range names {
		if err := validateDirentName(name); err != nil {
			return err
		}
	}
	return nil
}

func validateDirentName(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return fs.ErrInvalid
	}
	return nil
}

var _ unixfs.FSCursorOps = (*FSCursorOps)(nil)
