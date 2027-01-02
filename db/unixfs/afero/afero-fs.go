package unixfs_afero

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/spf13/afero"
)

// AferoFSName is the constant name used for Hydra UnixFS Afero filesystems.
const AferoFSName = "hydra/unixfs"

// AferoFS implements the Afero filesystem interface with a FSHandle.
//
// NOTE: filename arguments support paths containing separators (/).
type AferoFS struct {
	// ctx is the context.
	ctx context.Context
	// h is the filesystem handle.
	h *unixfs.FSHandle
	// t is a constant write timestamp.
	t atomic.Pointer[time.Time]
	// basePath is the path of any parent chroots.
	basePath string
}

// NewAferoFS constructs a new AferoFS from a FSHandle.
//
// if ts is nil, uses time.Now() on each call
// basePath should contain the path to this FSHandle.
func NewAferoFS(ctx context.Context, h *unixfs.FSHandle, basePath string, ts time.Time) *AferoFS {
	// Construct the AferoFS with a cleaned base path and an optional fixed write timestamp.
	if basePath == "" {
		basePath = "/"
	}
	basePath = path.Clean(basePath)
	afs := &AferoFS{ctx: ctx, h: h, basePath: basePath}
	if !ts.IsZero() {
		afs.SetOpTimestamp(ts)
	}
	return afs
}

// SetOpTimestamp sets the timestamp for FS write operations.
func (f *AferoFS) SetOpTimestamp(t time.Time) {
	f.t.Store(&t)
}

// GetOpTimestamp returns the current timestamp set to use for writes.
func (f *AferoFS) GetOpTimestamp() time.Time {
	ts := f.t.Load()
	if ts == nil {
		return time.Time{}
	}
	return *ts
}

// Name returns the name of this FileSystem.
func (f *AferoFS) Name() string {
	return AferoFSName
}

// Create creates a file in the filesystem, returning the file and an
// error, if any happens.
func (f *AferoFS) Create(name string) (afero.File, error) {
	// note: this OpenFile call has the same behavior as os.Create
	return f.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
}

// Mkdir creates a directory in the filesystem, return an error if any happens.
// Returns an error if the path already exists or the parent is not found.
func (f *AferoFS) Mkdir(name string, perm os.FileMode) error {
	// lookup and/or create all path components
	ts := f.timestamp()
	name = path.Clean(name)

	// Compute the new directory name and its parent path from the cleaned name.
	createDir := path.Base(name)
	parentDir := path.Dir(name)

	// lookup parent directory
	fsh, _, err := f.h.LookupPath(f.ctx, parentDir)
	if err != nil {
		if fsh != nil {
			fsh.Release()
		}
		return unixfs_errors.ToFs(err)
	}
	defer fsh.Release()

	// mkdir operation
	return unixfs_errors.ToFs(fsh.Mknod(
		f.ctx,
		true,
		[]string{createDir},
		unixfs.NewFSCursorNodeType_Dir(),
		perm,
		ts,
	))
}

// MkdirAll creates a directory path and all parents that does not exist
// yet.
func (f *AferoFS) MkdirAll(mpath string, perm os.FileMode) error {
	// Normalize the MkdirAll target path before cloning the handle.
	mpath = path.Clean(mpath)

	// Clone the filesystem handle so MkdirAllPath can create every missing parent.
	fsh, err := f.h.Clone(f.ctx)
	if err != nil {
		return unixfs_errors.ToFs(err)
	}
	defer fsh.Release()

	return unixfs_errors.ToFs(fsh.MkdirAllPath(f.ctx, mpath, perm, f.timestamp()))
}

// Open opens a file, returning it or an error, if any happens.
func (f *AferoFS) Open(name string) (afero.File, error) {
	fileHandle, _, err := f.h.LookupPath(f.ctx, name)
	if err != nil {
		if fileHandle != nil {
			fileHandle.Release()
		}
		return nil, unixfs_errors.ToFs(err)
	}
	return NewAferoFSFile(f.ctx, fileHandle.GetName(), fileHandle, os.O_RDONLY, f.timestamp()), nil
}

// OpenFile opens a file using the given flags and the given mode.
func (f *AferoFS) OpenFile(filepath string, flag int, perm os.FileMode) (afero.File, error) {
	// Clean the target path and split it into its parent directory and filename.
	filepath = path.Clean(filepath)
	filedir, filename := path.Split(filepath)

	// Resolve the parent directory handle, reusing the root handle for top-level files.
	var h *unixfs.FSHandle
	if filedir == "." {
		h = f.h
	} else {
		dirHandle, _, err := f.h.LookupPath(f.ctx, filedir)
		if err != nil {
			if dirHandle != nil {
				dirHandle.Release()
			}
			return nil, unixfs_errors.ToFs(err)
		}
		defer dirHandle.Release()
		h = dirHandle
	}

	// Look up the target file and reject conflicts when the exclusive flag is set.
	fileHandle, err := h.Lookup(f.ctx, filename)
	isExcl := unixfs.FlagIsExclusive(flag)
	if isExcl {
		if err == nil {
			fileHandle.Release()
			return nil, syscall.EEXIST
		}
		if err != unixfs_errors.ErrNotExist {
			if fileHandle != nil {
				fileHandle.Release()
			}
			return nil, unixfs_errors.ToFs(err)
		}
	}

	// Note: symlinks are not resolved on this path.
	// create the file if necessary
	if err == unixfs_errors.ErrNotExist {
		if !unixfs.FlagIsCreate(flag) {
			return nil, unixfs_errors.ToFs(err)
		}

		// create the file
		err = h.Mknod(
			f.ctx,
			isExcl,
			[]string{filename},
			unixfs.NewFSCursorNodeType_File(),
			perm&fs.ModePerm,
			f.timestamp(),
		)
		if err != nil {
			return nil, unixfs_errors.ToFs(err)
		}

		// re-open the file again
		fileHandle, err = h.Lookup(f.ctx, filename)
		if err == unixfs_errors.ErrNotExist {
			// bug or race condition
			return nil, errors.New("file did not exist after being created")
		}
	}
	if err != nil {
		if fileHandle != nil {
			fileHandle.Release()
		}
		return nil, unixfs_errors.ToFs(err)
	}

	// Empty the file when the flags ask for it and allow writes.
	if unixfs.FlagIsTruncate(flag) && !unixfs.FlagIsReadOnly(flag) {
		if err := fileHandle.Truncate(f.ctx, 0, f.timestamp()); err != nil {
			fileHandle.Release()
			return nil, unixfs_errors.ToFs(err)
		}
	}
	return NewAferoFSFile(f.ctx, fileHandle.GetName(), fileHandle, flag, f.timestamp()), nil
}

// Remove removes a file identified by name, returning an error, if any happens.
func (f *AferoFS) Remove(filepath string) error {
	return f.RemoveAll(filepath)
}

// RemoveAll removes a directory path and any children it contains. It returns
// nil if the path does not exist.
func (f *AferoFS) RemoveAll(filepath string) error {
	return unixfs_errors.ToFs(unixfs.RemoveAllWithPath(f.ctx, f.h, filepath, f.timestamp()))
}

// Rename renames a file.
func (f *AferoFS) Rename(oldpath, newpath string) error {
	return unixfs_errors.ToFs(unixfs.RenameWithPaths(f.ctx, f.h, oldpath, newpath, f.timestamp()))
}

// Stat returns a FileInfo describing the named file, or any error.
func (f *AferoFS) Stat(filepath string) (fs.FileInfo, error) {
	fi, err := unixfs.StatWithPath(f.ctx, f.h, filepath)
	return fi, unixfs_errors.ToFs(err)
}

// Chmod changes the mode of the named file to mode.
func (f *AferoFS) Chmod(filepath string, mode os.FileMode) error {
	return unixfs_errors.ToFs(unixfs.ChmodWithPath(f.ctx, f.h, filepath, mode, f.timestamp()))
}

// Chown changes the uid and gid of the named file.
func (f *AferoFS) Chown(name string, uid, gid int) error {
	// TODO: chown not supported.
	return syscall.EPERM
}

// Chtimes changes the access and modification times of the named file.
func (f *AferoFS) Chtimes(name string, atime time.Time, mtime time.Time) error {
	if mtime.IsZero() {
		mtime = f.timestamp()
	}
	return unixfs_errors.ToFs(unixfs.SetModTimestampWithPath(f.ctx, f.h, name, mtime))
}

// timestamp returns the timestamp to use for writes.
func (f *AferoFS) timestamp() time.Time {
	t := f.GetOpTimestamp()
	if t.IsZero() {
		return time.Now()
	}
	return t
}

// _ is a type assertion
var _ afero.Fs = (*AferoFS)(nil)
