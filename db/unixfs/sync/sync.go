package unixfs_sync

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// SyncOptions configures optional disk synchronization behaviors.
type SyncOptions struct {
	// PreserveXattrs restores non-privileged extended attributes stored on
	// UnixFS nodes onto the destination filesystem. Enable only when restoring
	// trusted backups; security.*, system.*, trusted.*, and transient macOS
	// attributes are always skipped.
	PreserveXattrs bool
	// PreserveLinkTarget writes each symbolic link target verbatim with
	// unixfs.JoinLinkTarget instead of cleaning it with path.Clean.
	PreserveLinkTarget bool
}

// Sync recursively synchronizes the contents of the UnixFS to disk.
//
// Attempts to skip files by checking size and modification time.
// The output path does not have to be empty when starting.
// filterCb is optional and is called with each element in the fs tree.
// Extended attributes are not written: a name such as security.capability can
// grant a program rights on this machine, and another member of a shared Space
// may have set it.
func Sync(
	ctx context.Context,
	outPath string,
	fsHandle *unixfs.FSHandle,
	deleteMode DeleteMode,
	filterCb FilterCb,
) error {
	return SyncWithOptions(ctx, outPath, fsHandle, deleteMode, filterCb, SyncOptions{})
}

// SyncWithOptions recursively synchronizes the contents of the UnixFS to disk
// using opts to control optional metadata restoration.
func SyncWithOptions(
	ctx context.Context,
	outPath string,
	fsHandle *unixfs.FSHandle,
	deleteMode DeleteMode,
	filterCb FilterCb,
	opts SyncOptions,
) error {
	// Reject released handles before creating the output directory.
	if fsHandle.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	if err := os.MkdirAll(outPath, 0o755); err != nil {
		return err
	}

	// Open the output root, which confines file time and permission writes.
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(absOut)
	if err != nil {
		return err
	}
	defer root.Close()

	// Construct the root-confined BillyFS and run the synchronization.
	outFS := &rootChtimesFS{Filesystem: osfs.New(absOut), root: root, outPath: absOut}
	return syncToBilly(ctx, outFS, fsHandle, deleteMode, filterCb, false, nil, opts)
}

// SyncFromDisk syncs from disk to the given UnixFS FSHandle.
func SyncFromDisk(
	ctx context.Context,
	destHandle *unixfs.FSHandle,
	srcPath string,
	deleteMode DeleteMode,
	filterCb FilterCb,
) error {
	return SyncFromFS(ctx, destHandle, os.DirFS(srcPath), deleteMode, filterCb)
}

// SyncFromFS syncs from the given fs.FS to the UnixFS FSHandle.
func SyncFromFS(
	ctx context.Context,
	destHandle *unixfs.FSHandle,
	srcFs fs.FS,
	deleteMode DeleteMode,
	filterCb FilterCb,
) error {
	// Open a cursor on the source filesystem for the sync.
	srcCursor, err := unixfs_iofs.NewFSCursor(srcFs)
	if err != nil {
		return err
	}
	defer srcCursor.Release()

	// Wrap the source cursor in a handle for the UnixFS traversal.
	diskRef, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		return err
	}
	defer diskRef.Release()

	return SyncToUnixfs(ctx, destHandle, diskRef, deleteMode, filterCb)
}
