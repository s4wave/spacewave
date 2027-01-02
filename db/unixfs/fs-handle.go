package unixfs

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/util/cqueue"
	"github.com/aperturerobotics/util/refcount"
	"github.com/pkg/errors"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// FSHandle is an open handle to a location in a FSTree.
// The handle may be released if the location ceases to exist.
type FSHandle struct {
	// isReleased indicates if the FSHandle is released.
	isReleased atomic.Bool
	// inode is the underlying inode.
	// this field changes only if the inode was moved to a different cursor path.
	inode atomic.Pointer[fsInode]
	// relCbs is an atomic last-in-first-out set of callbacks.
	relCbs cqueue.AtomicLIFO[func()]
	// pinned marks a pin reference the tree holds, which is not counted
	// as a caller handle.
	// immutable.
	pinned bool
	// refIdx is the handle's index in the refs of inode.
	// guarded by the rmtx of inode.
	refIdx int
}

// FSHandleBuilder satisfies the refcount resolver with a FSHandle.
type FSHandleBuilder = refcount.RefCountResolver[*FSHandle]

// NewFSHandle constructs a new FSHandle with a FSCursor.
// Note: the FSHandle will be released if the FSCursor is released.
func NewFSHandle(cursor FSCursor) (*FSHandle, error) {
	inode := newFsInode(nil, "", []FSCursor{cursor})
	return inode.addReferenceLocked(true)
}

// NewFSHandleWithPrefix constructs a new FSHandle with a FSCursor and follows a
// prefix.
//
// if mkdirPath is set, NewFSHandleWithPrefix tries to mkdir all elements
// of prefixPath.
func NewFSHandleWithPrefix(
	ctx context.Context,
	cursor FSCursor,
	prefixPath []string,
	mkdirPath bool,
	ts time.Time,
) (*FSHandle, error) {
	// Create the root handle.
	rootHandle, err := NewFSHandle(cursor)
	if err != nil {
		return nil, err
	}

	// Return the root when no prefix traversal is needed.
	if len(prefixPath) == 0 {
		return rootHandle, nil
	}

	// Create the requested prefix directories.
	// if mkdirPath is set, ensure the prefix exists first.
	if mkdirPath {
		err = rootHandle.MkdirAll(
			ctx,
			prefixPath,
			DefaultPermissions(NewFSCursorNodeType_Dir()),
			ts,
		)
		if err != nil {
			rootHandle.Release()
			return nil, err
		}
	}

	// Traverse the prefix and release the temporary root handle.
	// follow the new prefix path
	handle, _, err := rootHandle.LookupPathPts(ctx, prefixPath)

	// release the old root
	rootHandle.Release()

	// return the new handle
	return handle, err
}

// GetName returns the name of the inode.
func (h *FSHandle) GetName() string {
	return h.i().name
}

// CheckReleased checks if the handle is released without locking anything.
func (h *FSHandle) CheckReleased() bool {
	return h.isReleased.Load()
}

// AddReleaseCallback adds a callback that will be called when the FSHandle is released.
// May be called immediately (in the same call as AddReleaseCallback).
func (h *FSHandle) AddReleaseCallback(rcb func()) {
	// Ignore nil callbacks.
	if rcb == nil {
		return
	}

	// Wrap the callback so release invokes it once.
	var once atomic.Bool
	cb := func() {
		if once.CompareAndSwap(false, true) {
			rcb()
		}
	}
	h.relCbs.Push(cb)

	// Handle an already-released handle without locking.
	// fast path
	if h.CheckReleased() {
		cb()
		return
	}

	// Register the callback on the current inode, retrying replacement races.
	// slow path
	for {
		inode := h.i()
		if inode.checkReleased() {
			cb()
			return
		}
		inode.relCbs.Push(cb)

		// if the inode was released or changed on h, continue & retry
		if inode.checkReleased() || h.i() != inode {
			continue
		}
		break
	}
}

// AccessOps accesses the FSCursor and FSCursorOps handles at the inode.
// It commits buffered writes at the inode first, so the ops see every write.
// It may take some time for the handles to be resolved.
// The handle and/or cursor may be released at any time and return unixfs_errors.ErrReleased.
//
// If ctx is canceled, returns context.Canceled.
// If cb returns unixfs_errors.ErrReleased, resolves the ops object & tries again.
// If cb returns any other value, returns that value.
// Note: do not call Release() on the FSCursorOps object.
func (h *FSHandle) AccessOps(ctx context.Context, cb func(cursor FSCursor, ops FSCursorOps) error) error {
	inode := h.i()
	if err := inode.sync(ctx); err != nil {
		return err
	}
	return inode.accessInode(ctx, cb)
}

// GetOps resolves and returns the FSCursor and FSCursorOps once.
// Note: callers may want to use AccessOps for the ErrReleased retry logic.
// Note: do not call Release() on the returned FSCursorOps object.
func (h *FSHandle) GetOps(ctx context.Context) (FSCursor, FSCursorOps, error) {
	var cursor FSCursor
	var val FSCursorOps
	err := h.AccessOps(ctx, func(fsCursor FSCursor, fsOps FSCursorOps) error {
		if fsOps.CheckReleased() || fsCursor.CheckReleased() {
			return unixfs_errors.ErrReleased
		}
		cursor, val = fsCursor, fsOps
		return nil
	})
	return cursor, val, err
}

// GetFileInfo constructs a file info object and creation time for the inode at handle.
// The size and modification time include buffered writes.
func (h *FSHandle) GetFileInfo(ctx context.Context) (fs.FileInfo, error) {
	// Read the extent of buffered writes.
	inode := h.i()
	end, ts, err := inode.buffered(ctx)
	if err != nil {
		return nil, err
	}

	// Read permissions, size, and timestamps from the cursor.
	var fileInfo fs.FileInfo
	err = inode.accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		// Read the committed attributes.
		permissions, err := ops.GetPermissions(ctx)
		if err != nil {
			return err
		}
		mode := NodeTypeToMode(ops, permissions)
		size, err := ops.GetSize(ctx)
		if err != nil {
			return err
		}
		modTime, err := ops.GetModTimestamp(ctx)
		if err != nil {
			return err
		}

		// Extend them by the buffered writes.
		if ts.After(modTime) {
			modTime = ts
		}
		fileInfo = NewFileInfo(ops.GetName(), max(int64(size), end), mode, modTime) //nolint:gosec
		return nil
	})
	return fileInfo, err
}

// GetNodeType returns the FSCursor node type.
func (h *FSHandle) GetNodeType(ctx context.Context) (FSCursorNodeType, error) {
	var nodeType FSCursorNodeType
	err := h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		nodeType = ops
		return nil
	})
	return nodeType, err
}

// GetSize returns the size of the inode (in bytes), including buffered writes.
// Usually applicable only if the node is a FILE.
func (h *FSHandle) GetSize(ctx context.Context) (uint64, error) {
	// Read the extent of buffered writes.
	inode := h.i()
	end, _, err := inode.buffered(ctx)
	if err != nil {
		return 0, err
	}

	// Read the committed size and extend it by the buffered writes.
	var size uint64
	err = inode.accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		var err error
		size, err = ops.GetSize(ctx)
		return err
	})
	return max(size, uint64(end)), err //nolint:gosec
}

// GetOptimalWriteSize returns the optimal write size for the node.
// Usually applicable only if the node is a FILE.
func (h *FSHandle) GetOptimalWriteSize(ctx context.Context) (int64, error) {
	var size int64
	err := h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		var err error
		size, err = ops.GetOptimalWriteSize(ctx)
		return err
	})
	return size, err
}

// GetModTimestamp returns the modification time, including buffered writes.
func (h *FSHandle) GetModTimestamp(ctx context.Context) (time.Time, error) {
	// Read the timestamp of buffered writes.
	inode := h.i()
	_, ts, err := inode.buffered(ctx)
	if err != nil {
		return time.Time{}, err
	}

	// Read the committed timestamp and keep the later one.
	var mtime time.Time
	err = inode.accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		var err error
		mtime, err = ops.GetModTimestamp(ctx)
		return err
	})
	if ts.After(mtime) {
		mtime = ts
	}
	return mtime, err
}

// GetPermissions returns the permissions bits of the file mode.
// The file mode portion of the value is ignored.
func (h *FSHandle) GetPermissions(ctx context.Context) (fm fs.FileMode, err error) {
	err = h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		var berr error
		fm, berr = ops.GetPermissions(ctx)
		return berr
	})
	return
}

// SetPermissions updates the permissions bits of the file mode.
// The file mode portion of the value is ignored.
func (h *FSHandle) SetPermissions(ctx context.Context, permissions fs.FileMode, t time.Time) error {
	return h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		return ops.SetPermissions(ctx, permissions, t)
	})
}

// SetModTimestamp updates the modification timestamp of the node.
func (h *FSHandle) SetModTimestamp(ctx context.Context, mtime time.Time) error {
	return h.AccessOps(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		return ops.SetModTimestamp(ctx, mtime)
	})
}

// ReadAt reads from a location in a File node.
func (h *FSHandle) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	var read int64
	err := h.AccessOps(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		if !ops.GetIsFile() {
			return unixfs_errors.ErrNotFile
		}

		var err error
		read, err = ops.ReadAt(ctx, offset, data)
		return err
	})
	return read, err
}

// WriteAt writes to an offset in a file node.
//
// Contiguous writes smaller than the file's optimal write size are buffered
// at the inode, as in a page cache, and may return before they commit. Every
// handle at the inode reads them. Sync and Release commit them. An idle
// writer's buffer commits after a short delay, and a failure of that commit
// is returned by the next operation on the inode.
// If the node isn't a file node, returns ErrNotFile.
func (h *FSHandle) WriteAt(ctx context.Context, offset int64, data []byte, ts time.Time) error {
	return h.i().writeAt(ctx, offset, data, ts)
}

// Sync commits every buffered write in the tree holding the handle and
// returns the first error, including an earlier commit that failed.
func (h *FSHandle) Sync(ctx context.Context) error {
	return h.i().syncTree(ctx)
}

// SetFlushContext ends the commits of buffered writes that no operation asked
// for, on the idle timer or a Release, when ctx ends. It applies to the whole tree
// holding the handle. Writes still buffered then are lost and reported as any
// other failed commit. Without it, a store that never answers holds up a Release
// forever.
func (h *FSHandle) SetFlushContext(ctx context.Context) {
	// Set it on the tree.
	t := h.i().tree()
	t.mtx.Lock()
	defer t.mtx.Unlock()
	t.ctx = ctx
}

// OnWriteLost sets fn as the function told of every buffered write to the file
// at h that could not be stored. An operation through any handle, the idle timer
// or a Release can commit such a write, so a caller that owes the writer a result
// needs this. No operation returns such a failure any more. fn replaces the
// function set before. It runs while the file's writes wait and must not use the
// file.
func (h *FSHandle) OnWriteLost(ctx context.Context, fn func(error)) error {
	// Set it between two writes.
	w := &h.i().w
	release, err := w.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	w.lost = fn
	return nil
}

// Truncate shrinks or extends a file to the specified size.
// The extended part will be a sparse range (hole) reading as zeros.
func (h *FSHandle) Truncate(ctx context.Context, nsize uint64, ts time.Time) error {
	return h.AccessOps(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		if !ops.GetIsFile() {
			return unixfs_errors.ErrNotFile
		}

		return ops.Truncate(ctx, nsize, ts)
	})
}

// ReaddirAll reads all directory entries.
//
// A cursor released partway through the listing restarts it on a new cursor. cb
// then gets only the entries it has not accepted yet, so it sees no name twice.
func (h *FSHandle) ReaddirAll(ctx context.Context, skip uint64, cb func(ent FSCursorDirent) error) error {
	var accepted []string
	return h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		// Collect the names an earlier attempt delivered.
		var seen map[string]struct{}
		if len(accepted) != 0 {
			seen = make(map[string]struct{}, len(accepted))
			for _, name := range accepted {
				seen[name] = struct{}{}
			}
		}

		// Deliver the rest, recording each name once cb accepts it.
		return ops.ReaddirAll(ctx, skip, func(ent FSCursorDirent) error {
			// Skip an entry cb already has.
			name := ent.GetName()
			if _, ok := seen[name]; ok {
				return nil
			}

			// Record the entry only if cb accepts it.
			if err := cb(ent); err != nil {
				return err
			}
			accepted = append(accepted, name)
			return nil
		})
	})
}

// Lookup looks up a child entry in a directory.
// Returns ErrNotExist if the child entry was not found.
// Returns ErrReleased if the reference has been released.
// Creates a new FSCursor at the new location.
//
// A lookup that found the child or found it missing pins the directory it
// looked through, so the next lookup in it reuses its resolved cursors and
// decoded node. Other errors pin nothing, so files never take pin slots.
func (h *FSHandle) Lookup(ctx context.Context, name string) (*FSHandle, error) {
	// Look up the child, then pin the directory it was looked up in.
	nh, err := h.i().lookup(ctx, name)
	if err == nil || errors.Is(err, unixfs_errors.ErrNotExist) {
		h.pin(ctx)
	}
	return nh, err
}

// LookupPath looks up a path and returns the last FSHandle that was traversed.
//
// Use empty string "" or / for the root.
// Returns ErrNotExist if the entry was not found.
// Returns ErrReleased if the handle has been released.
//
// ErrNotExist is returned if not found and the FSHandle of the parent of the
// element, and the subset of pathParts that is the path to the returned node.
//
// Check if fsHandle is not nil and release it even if an error is returned.
func (h *FSHandle) LookupPath(ctx context.Context, filePath string) (*FSHandle, []string, error) {
	// ignore absolute paths: treat them as relative to ./
	pathParts, err := CleanSplitValidateRelativePath(filePath)
	if err != nil {
		return nil, nil, &fs.PathError{
			Op:   "lookup",
			Path: filePath,
			Err:  err,
		}
	}

	return h.LookupPathPts(ctx, pathParts)
}

// LookupPathHandles recursively traverses the path, returning a handle pointing
// to the target. Returns the subset of filePath that was traversed.
//
// Use empty string "" or / for the root.
// Returns ErrNotExist if the entry was not found.
// Returns ErrReleased if the handle has been released.
//
// ErrNotExist is returned if not found and the FSHandle of the parent of the
// element, and the subset of pathParts that is the path to the returned node.
//
// Check if fsHandle is not nil and release it even if an error is returned.
func (h *FSHandle) LookupPathHandles(ctx context.Context, filePath string) ([]*FSHandle, []string, error) {
	// ignore absolute paths: treat them as relative to ./
	pathParts, err := CleanSplitValidateRelativePath(filePath)
	if err != nil {
		return nil, nil, &fs.PathError{
			Op:   "lookup",
			Path: filePath,
			Err:  err,
		}
	}

	return h.LookupPathPtsHandles(ctx, pathParts)
}

// LookupPathPts looks up a path and returns the subset of pathParts that were
// traversed.
//
// All handles in the path except for the returned one are released. The caller
// only needs to release the returned handle, if any.
//
// ErrNotExist is returned if not found and the FSHandle of the parent of the
// element, and the subset of pathParts that is the path to the returned node.
//
// Check if fsHandle is not nil and release it even if an error is returned.
func (h *FSHandle) LookupPathPts(ctx context.Context, pathParts []string) (*FSHandle, []string, error) {
	// Clone the starting handle for path traversal.
	outHandle, err := h.Clone(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Traverse each non-empty path component.
	for i, pathPart := range pathParts {
		// these path components should not be given but handle them anyway
		if pathPart == "." || pathPart == "" {
			continue
		}

		// Step to the child; Lookup pins the directory it passes through.
		nh, err := outHandle.Lookup(ctx, pathPart)
		if err != nil {
			return outHandle, pathParts[:i], err
		}

		outHandle.Release() // release parent handle
		outHandle = nh
	}
	return outHandle, pathParts, nil
}

// LookupPathPtsHandles looks up a path and returns the subset of pathParts that
// were traversed.
//
// Returns the FSHandles for each part of pathParts plus index 0 for a clone of h.
//
// Unlike LookupPathPts, the handles in the list are not released, and the
// caller is therefore responsible for releasing all of the handles when done.
//
// ErrNotExist is returned if not found and the FSHandle of the parent of the
// element, and the subset of pathParts that is the path to the returned node.
// Check if handles is empty and release them even if an error is returned.
func (h *FSHandle) LookupPathPtsHandles(ctx context.Context, pathParts []string) ([]*FSHandle, []string, error) {
	// Clone the starting handle for retained path traversal.
	currHandle, err := h.Clone(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Retain the starting handle before visiting child components.
	handles := make([]*FSHandle, 1, len(pathParts)+1)
	handles[0] = currHandle

	// Traverse the path while retaining each resolved handle.
	for i, pathPart := range pathParts {
		// these path components should not be given but handle them anyway
		if pathPart == "." || pathPart == "" {
			continue
		}

		nextHandle, err := currHandle.Lookup(ctx, pathPart)
		if err != nil {
			if nextHandle != nil {
				nextHandle.Release()
			}
			return handles, pathParts[:i], err
		}

		currHandle = nextHandle
		handles = append(handles, nextHandle)
	}

	return handles, pathParts, nil
}

// Mknod creates child entries in a directory.
// inode must be a directory.
// Passing 0 for permissions sets defaults.
// Any non-permissions bits in permissions are ignored.
// If checkExist is set, an existing name returns ErrExist.
func (h *FSHandle) Mknod(
	ctx context.Context,
	checkExist bool,
	names []string,
	nodeType FSCursorNodeType,
	permissions fs.FileMode,
	ts time.Time,
) error {
	return h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		return ops.Mknod(ctx, checkExist, names, nodeType, permissions, ts)
	})
}

// MkdirAllPath creates a directory named path, along with any necessary parents,
// and returns nil, or else returns an error. The permission bits perm are used
// for all directories that MkdirAllPath creates. If path is/ already a directory,
// MkdirAllPath does nothing and returns nil.
func (h *FSHandle) MkdirAllPath(ctx context.Context, filepath string, perm fs.FileMode, ts time.Time) error {
	if filepath == "" || filepath == "." {
		return nil
	}

	// ignore absolute paths: treat them as relative to ./
	dirPath, _ := SplitPath(filepath)
	return h.MkdirAll(ctx, dirPath, perm, ts)
}

// MkdirAll creates a directory named path, along with any necessary parents,
// and returns nil, or else returns an error. The permission bits perm are used
// for all directories that MkdirAll creates. If path is/ already a directory,
// MkdirAll does nothing and returns nil.
func (h *FSHandle) MkdirAll(ctx context.Context, dirPath []string, perm fs.FileMode, ts time.Time) error {
	// Clone the starting directory handle.
	dirHandle, err := h.Clone(ctx)
	if err != nil {
		return err
	}

	// Resolve or create each directory component.
	for _, pname := range dirPath {
		if pname == "." {
			continue
		}

		// check if exists
		dh, err := dirHandle.Lookup(ctx, pname)
		if err == unixfs_errors.ErrNotExist {
			// create dir
			err = dirHandle.Mknod(ctx, false, []string{pname}, NewFSCursorNodeType_Dir(), perm, ts)
			if err != nil {
				dirHandle.Release()
				return err
			}

			// lookup again
			dh, err = dirHandle.Lookup(ctx, pname)
		}
		dirHandle.Release()
		dirHandle = dh
		if err == nil {
			// check the entry is a dir
			var nt FSCursorNodeType
			nt, err = dirHandle.GetNodeType(ctx)
			if err == nil && !nt.GetIsDirectory() {
				err = unixfs_errors.ErrNotDirectory
			}
		}
		if err != nil {
			if dh != nil {
				dh.Release()
			}
			return err
		}
	}

	// Release the final directory handle.
	// done
	dirHandle.Release()
	return nil
}

// MkdirLookup looks up a directory in the handle, creates the directory if
// the directory does not exist, then looks up again and returns the new handle.
func (h *FSHandle) MkdirLookup(ctx context.Context, name string, perm fs.FileMode, ts time.Time) (*FSHandle, error) {
	// Resolve or create the requested directory entry.
	dir, err := h.Lookup(ctx, name)
	if err == unixfs_errors.ErrNotExist {
		// Create directory
		err = h.Mknod(ctx, false, []string{name}, NewFSCursorNodeType_Dir(), perm, ts)
		if err != nil {
			return nil, err
		}

		// Lookup again
		dir, err = h.Lookup(ctx, name)
	}
	if err != nil {
		return nil, err
	}

	// Check if the entry is a directory
	nt, err := dir.GetNodeType(ctx)
	if err != nil {
		dir.Release()
		return nil, err
	}
	if !nt.GetIsDirectory() {
		dir.Release()
		return nil, unixfs_errors.ErrNotDirectory
	}

	return dir, nil
}

// MkdirAllLookup creates a directory named path, along with any necessary parents,
// and returns the handle to the last created or existing directory, or else returns an error.
// The permission bits perm are used for all directories that MkdirAllLookup creates.
// If path is already a directory, MkdirAllLookup returns the handle to that directory.
func (h *FSHandle) MkdirAllLookup(ctx context.Context, dirPath []string, perm fs.FileMode, ts time.Time) (*FSHandle, error) {
	// Clone the starting directory for the returned path handle.
	currHandle, err := h.Clone(ctx)
	if err != nil {
		return nil, err
	}
	if len(dirPath) == 0 {
		return currHandle, nil
	}

	// Create or resolve each remaining directory component.
	for _, pname := range dirPath {
		if pname == "." {
			continue
		}
		newHandle, err := currHandle.MkdirLookup(ctx, pname, perm, ts)
		currHandle.Release()
		if err != nil {
			return nil, err
		}
		currHandle = newHandle
	}

	return currHandle, nil
}

// MkdirAllPathLookup is similar to MkdirAllLookup but takes a string path instead of a slice of path components.
func (h *FSHandle) MkdirAllPathLookup(ctx context.Context, filepath string, perm fs.FileMode, ts time.Time) (*FSHandle, error) {
	if filepath == "" || filepath == "." {
		return h.Clone(ctx)
	}

	// ignore absolute paths: treat them as relative to ./
	dirPath, _ := SplitPath(filepath)
	return h.MkdirAllLookup(ctx, dirPath, perm, ts)
}

// Symlink creates a symbolic link from a location to a path.
func (h *FSHandle) Symlink(ctx context.Context, checkExist bool, name string, target []string, targetIsAbsolute bool, ts time.Time) error {
	if len(name) == 0 || len(target) == 0 {
		return unixfs_errors.ErrEmptyPath
	}
	return h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		return ops.Symlink(ctx, checkExist, name, target, targetIsAbsolute, ts)
	})
}

// Readlink reads a symbolic link contents.
// If name is empty, reads the link at the FSHandle.
// Returns ErrNotSymlink if not a symbolic link.
// Returns the path, if the symlink is absolute, and any error.
func (h *FSHandle) Readlink(ctx context.Context, name string) ([]string, bool, error) {
	// Use the current handle or open the named symbolic link.
	handle := h
	if len(name) != 0 {
		var err error
		handle, err = h.Lookup(ctx, name)
		if err != nil {
			return nil, false, err
		}
		defer handle.Release()
	}

	// Read the link target and whether it is absolute.
	var link []string
	var isAbs bool
	err := handle.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		var err error
		link, isAbs, err = ops.Readlink(ctx, "")
		return err
	})
	return link, isAbs, err
}

// Copy recursively copies a location to a destination, overwriting destination.
//
// The source and destination must be from the same inode tree.
func (h *FSHandle) Copy(ctx context.Context, dest *FSHandle, destName string, ts time.Time) error {
	if h == nil || dest == nil || dest.CheckReleased() || h.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if h == dest {
		// TODO: copy to self?
		return nil
	}

	// Commit buffered writes the copy may read or replace.
	if err := h.i().syncTree(ctx); err != nil {
		return err
	}

	// access source inode
	return h.i().accessInode(ctx, func(_ FSCursor, srcOps FSCursorOps) error {
		// access destination inode
		return dest.i().accessInode(ctx, func(_ FSCursor, destOps FSCursorOps) error {
			// Try the optimized copy from src -> dest.
			done, err := srcOps.CopyTo(ctx, destOps, destName, ts)
			if err != nil || done {
				return err
			}

			// Try the optimized copy from dest <- src.
			done, err = destOps.CopyFrom(ctx, destName, srcOps, ts)
			if err != nil || done {
				return err
			}

			// No optimized path exists and cross-location recursive copy
			// is not implemented.
			return errors.Errorf("unable to copy between these locations")
		})
	})
}

// Rename recursively moves a source path to a destination, overwriting destination.
//
// The source and destination must be from the same inode tree.
func (h *FSHandle) Rename(ctx context.Context, dest *FSHandle, destName string, ts time.Time) error {
	// Both handles must be live.
	if h == nil || dest == nil || dest.CheckReleased() || h.CheckReleased() {
		return unixfs_errors.ErrReleased
	}

	// Commit buffered writes under the moved or replaced locations, whose
	// inodes the rename releases.
	if err := h.i().syncTree(ctx); err != nil {
		return err
	}

	// attempt to lock src and destination
	var srcLoc, destParent *fsInode
	var relSrcLoc, relDestParent func()
	var err error
	lockedNodes := make(map[*fsInode]func())

	// staleTries counts moves retried because an ops object was released
	// under them, bounded by fsInodeTries as accessInode bounds its retries.
	var staleTries int
	relLockedNodes := func() {
		for i, rel := range lockedNodes {
			rel()
			delete(lockedNodes, i)
		}
	}
	defer relLockedNodes()
	for {
		if err := ctx.Err(); err != nil {
			return context.Canceled
		}

		srcLoc, destParent = h.i(), dest.i()

		// check if srcLoc is destParent
		if srcLoc == destParent {
			return unixfs_errors.ErrMoveToSelf
		}

		// check if srcLoc is a parent of destParent
		for nn := destParent.parent; nn != nil; nn = nn.parent {
			if nn == srcLoc {
				return unixfs_errors.ErrMoveToSelf
			}
		}

		// To prevent deadlock, if the second lock is unavailable, unlock both
		// and try locking in the opposite order.
		relSrcLoc, err = srcLoc.rmtx.Lock(ctx, true)
		if err != nil {
			return err
		}

		var locked bool
		relDestParent, locked = destParent.rmtx.TryLock(true)
		if !locked {
			relSrcLoc()
			relDestParent, err = destParent.rmtx.Lock(ctx, true)
			if err != nil {
				return err
			}

			relSrcLoc, locked = srcLoc.rmtx.TryLock(true)
			if !locked {
				relDestParent()
				continue
			}
		}

		// check that both are not released
		if _, err := srcLoc.checkReleasedWithErr(); err != nil {
			relSrcLoc()
			relDestParent()
			return err
		}
		if _, err := destParent.checkReleasedWithErr(); err != nil {
			relDestParent()
			relSrcLoc()
			return err
		}

		// if either inode is resolving fsOps, wait
		srcLocWait := srcLoc.fsWait
		if srcLocWait != nil {
			select {
			case <-srcLocWait:
				srcLocWait, srcLoc.fsWait = nil, nil
			default:
			}
		}

		dstLocWait := destParent.fsWait
		if dstLocWait != nil {
			select {
			case <-dstLocWait:
				dstLocWait, destParent.fsWait = nil, nil
			default:
			}
		}

		if srcLocWait != nil {
			relSrcLoc()
			relDestParent()
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-srcLocWait:
				continue
			}
		}

		if dstLocWait != nil {
			relDestParent()
			relSrcLoc()
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-dstLocWait:
				continue
			}
		}

		// resolve fsOps for src and dest
		fsOpsSrc := srcLoc.fsOps
		if fsOpsSrc == nil || fsOpsSrc.CheckReleased() {
			// release the destination loc for now
			relDestParent()

			// Perform the lookup
			fsWait := make(chan struct{})
			srcLoc.fsWait = fsWait

			// expects mtx to be locked on entry & released on exit.
			if err := srcLoc.resolveOpsRoutineLocked(ctx, fsWait, relSrcLoc); err != nil {
				return err
			}
			continue
		}

		fsOpsDest := destParent.fsOps
		if fsOpsDest == nil || fsOpsDest.CheckReleased() {
			// release the src loc for now
			relSrcLoc()

			// Perform the lookup
			fsWait := make(chan struct{})
			destParent.fsWait = fsWait

			// expects mtx to be locked on entry & released on exit.
			if err := destParent.resolveOpsRoutineLocked(ctx, fsWait, relDestParent); err != nil {
				return err
			}
			continue
		}

		// srcLoc and destParent are locked
		lockedNodes[srcLoc] = relSrcLoc
		lockedNodes[destParent] = relDestParent

		// lock their children as well
		// note: the locks are always taken in parent -> child order
		nodStk := []*fsInode{srcLoc, destParent}
		for len(nodStk) != 0 {
			// pop 1 from nodStk
			nod := nodStk[len(nodStk)-1]
			nodStk[len(nodStk)-1] = nil
			nodStk = nodStk[:len(nodStk)-1]

			for _, nodChild := range nod.children {
				if _, ok := lockedNodes[nodChild]; ok {
					continue
				}

				rel, err := nodChild.rmtx.Lock(ctx, true)
				if err != nil {
					return err
				}

				// ignore if released or if no refs + children
				if nodChild.checkReleased() || nodChild.releaseIfNecessaryLocked() {
					rel()
					continue
				}

				lockedNodes[nodChild] = rel
				nodStk = append(nodStk, nodChild)
			}
		}

		// if the nodes were released during the steps above, retry.
		if fsOpsSrc.CheckReleased() || fsOpsDest.CheckReleased() {
			relLockedNodes()
			continue
		}

		// retryStale reports if a move failed because an ops object was
		// released after the checks above, as over RPC when the server
		// releases a cursor before the client hears of it. The caller then
		// unlocks and resolves the ops again.
		retryStale := func(err error) bool {
			// Retry only a release seen by an ops object, within the bound.
			if err != unixfs_errors.ErrReleased || staleTries >= fsInodeTries {
				return false
			}
			if !fsOpsSrc.CheckReleased() && !fsOpsDest.CheckReleased() {
				return false
			}
			staleTries++
			relLockedNodes()
			return true
		}

		// Try the optimized move from src -> dest.
		done, err := fsOpsSrc.MoveTo(ctx, fsOpsDest, destName, ts)
		if retryStale(err) {
			continue
		}
		if err != nil {
			return err
		}
		if done {
			break
		}

		// Try the optimized move from dest <- src.
		done, err = fsOpsDest.MoveFrom(ctx, destName, fsOpsSrc, ts)
		if retryStale(err) {
			continue
		}
		if err != nil {
			return err
		}
		if done {
			break
		}

		// No optimized path exists, so cross-location moves return an error.
		return unixfs_errors.ErrCrossFsRename
	}

	// successful rename: the source location has likely already been released,
	// and the destination location should have had a change callback called.

	// remove the source inode from the parent children list
	if parent := srcLoc.parent; parent != nil {
		oldChild, oldChildIdx := parent.findChildInode(srcLoc.name, false)
		if oldChild != nil {
			// remove the old child from the parent
			parent.removeChildInodeAtIdx(oldChildIdx)

			// release the old child if it's not srcLoc (unlikely)
			if oldChild != srcLoc {
				oldChild.releaseWithChildrenLocked(nil)
			}
		}
	}

	// destination parent was released: nothing further can be done from here.
	if destParent.checkReleased() {
		destParent.releaseLocked(unixfs_errors.ErrReleased)
		return unixfs_errors.ErrReleased
	}

	// lookup or create the destination inode location
	destLoc, destLocIdx := destParent.findChildInode(destName, true)
	if destLoc == nil {
		// child inode not found, insert at insertidx.
		destLoc = newFsInode(destParent, destName, nil)
		destParent.children = slices.Insert(destParent.children, destLocIdx, destLoc)
	}

	// merge srcLoc -> destLoc: moving refs and children
	destLoc.mergeWithNodeLocked(srcLoc, unixfs_errors.ErrReleased)

	// recursively release / clear all fs cursors and ops for destLoc
	destLoc.clearCursorsWithChildrenLocked()

	// done
	return nil
}

// MknodWithContent creates a file entry with content written atomically.
// The inode at h must be a directory.
// The new file appears fully formed with all content written.
func (h *FSHandle) MknodWithContent(
	ctx context.Context,
	name string,
	nodeType FSCursorNodeType,
	dataLen int64,
	rdr io.Reader,
	permissions fs.FileMode,
	ts time.Time,
) error {
	return h.i().accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		// A backend must opt in before it can enforce a publication precondition.
		if IsExclusiveFileCreate(ctx) || len(ExpectedFileVersion(ctx)) != 0 {
			if _, ok := ops.(ConditionalFilePublisher); !ok {
				return errors.New("filesystem does not support conditional file publication")
			}
		}
		return ops.MknodWithContent(ctx, name, nodeType, dataLen, rdr, permissions, ts)
	})
}

// RenameEntry moves the child name to destName in dest as rename(2) does: it
// replaces a file or an empty directory there and returns ErrNotEmpty for a
// directory with entries. Renaming an entry to itself changes nothing. Rename
// replaces any tree.
//
// An entry another writer adds between the check and the move is replaced with
// the directory.
func (h *FSHandle) RenameEntry(ctx context.Context, name string, dest *FSHandle, destName string, ts time.Time) error {
	// Open the moved entry and check the one it replaces.
	child, err := h.Lookup(ctx, name)
	if err != nil {
		return err
	}
	defer child.Release()
	if h.i() == dest.i() && name == destName {
		return nil
	}
	if err := dest.checkEntryEmpty(ctx, destName); err != nil && !errors.Is(err, unixfs_errors.ErrNotExist) {
		return err
	}
	return child.Rename(ctx, dest, destName, ts)
}

// RemoveEntry removes the child name as unlink(2) and rmdir(2) do: it returns
// ErrNotExist when there is none and ErrNotEmpty for a directory with entries.
// Remove deletes a whole tree and ignores missing names.
//
// An entry another writer adds between the check and the removal is removed with
// the directory.
func (h *FSHandle) RemoveEntry(ctx context.Context, name string, ts time.Time) error {
	if err := h.checkEntryEmpty(ctx, name); err != nil {
		return err
	}
	return h.Remove(ctx, []string{name}, ts)
}

// checkEntryEmpty returns ErrNotEmpty when the child name is a directory with
// entries.
func (h *FSHandle) checkEntryEmpty(ctx context.Context, name string) error {
	// Open the child.
	child, err := h.Lookup(ctx, name)
	if err != nil {
		return err
	}
	defer child.Release()

	// Fail at a directory's first entry.
	nodeType, err := child.GetNodeType(ctx)
	if err != nil || !nodeType.GetIsDirectory() {
		return err
	}
	return child.ReaddirAll(ctx, 0, func(FSCursorDirent) error {
		return unixfs_errors.ErrNotEmpty
	})
}

// Remove removes entries from a directory. Removing a directory removes
// everything below it.
func (h *FSHandle) Remove(ctx context.Context, names []string, ts time.Time) error {
	if len(names) == 0 {
		return nil
	}

	// Commit buffered writes before their inodes are released.
	inode := h.i()
	if err := inode.syncTree(ctx); err != nil {
		return err
	}
	return inode.accessInode(ctx, func(cursor FSCursor, ops FSCursorOps) error {
		return ops.Remove(ctx, names, ts)
	})
}

// Clone makes a copy of the FSHandle.
func (h *FSHandle) Clone(ctx context.Context) (*FSHandle, error) {
	// Use a background context when cloning without a caller context.
	if ctx == nil {
		ctx = context.Background()
	}

	// Lock the inode while adding the cloned handle reference.
	inode := h.i()
	rel, err := inode.rmtx.Lock(ctx, true)
	if err != nil {
		return nil, err
	}
	defer rel()

	return inode.addReferenceLocked(true)
}

// Release commits the buffered writes at the handle's inode and releases the
// FSHandle. Releasing a root handle commits the buffered writes of the whole
// tree, so its owner reads a complete root afterward. Call Sync first to
// observe a commit error. Unreported failures remain pending for other handles.
func (h *FSHandle) Release() {
	// Release once.
	if h.isReleased.Swap(true) {
		// already released
		return
	}

	// Commit buffered writes, then drop the reference and any inodes it kept.
	inode := h.i()
	if inode.parent == nil {
		for _, node := range inode.tree().snapshot() {
			node.flushUnreported()
		}
	} else {
		inode.flushUnreported()
	}
	for {
		rel, err := inode.rmtx.Lock(context.Background(), true)
		if err != nil {
			break
		}

		// Follow a rename that moved the handle before the lock.
		if next := h.i(); next != inode {
			rel()
			inode = next
			continue
		}
		inode.removeRefLocked(h)
		rel()
		inode.releaseParentsIfNecessary()
		break
	}

	// Release the tree's pins with its last caller handle, which releases
	// the inodes they kept.
	if !h.pinned {
		for _, ph := range inode.root().pins.dropHandle() {
			ph.Release()
		}
	}

	// Run the release callbacks.
	for {
		relCb := h.relCbs.Pop()
		if relCb == nil {
			break
		}
		relCb()
	}
}

// i returns the inode.
func (h *FSHandle) i() *fsInode {
	return h.inode.Load()
}
