package unixfs_scratch

import (
	"errors"
	"io"
	"io/fs"
	"path"
	"time"

	"github.com/go-git/go-billy/v6"
)

// file is an open file of an FS.
type file struct {
	// File is the open file that holds the contents.
	billy.File
	// fs is the filesystem that has the file.
	fs *FS
	// node is the file.
	node *node
	// name is the path that opened the file.
	name string
}

// Name returns the path that opened the file.
func (f *file) Name() string {
	return f.name
}

// Stat describes the file.
func (f *file) Stat() (fs.FileInfo, error) {
	f.fs.mtx.Lock()
	defer f.fs.mtx.Unlock()
	return f.fs.info(path.Base(f.name), f.node)
}

// Read reads from the backing file and wraps local I/O errors.
func (f *file) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, wrapStorageError(err)
	}
	return n, err
}

// ReadAt reads at offset off from the backing file and wraps local I/O errors.
func (f *file) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.File.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, wrapStorageError(err)
	}
	return n, err
}

// Write writes at the current offset.
func (f *file) Write(p []byte) (int, error) {
	f.touch()
	n, err := f.File.Write(p)
	return n, wrapStorageError(err)
}

// WriteAt writes at the offset off.
func (f *file) WriteAt(p []byte, off int64) (int, error) {
	f.touch()
	n, err := f.File.WriteAt(p, off)
	return n, wrapStorageError(err)
}

// Truncate changes the size of the file.
func (f *file) Truncate(size int64) error {
	f.touch()
	return wrapStorageError(f.File.Truncate(size))
}

// Close closes the backing file and wraps local I/O errors.
func (f *file) Close() error {
	return wrapStorageError(f.File.Close())
}

// touch gives the file the time of a write.
func (f *file) touch() {
	f.fs.mtx.Lock()
	defer f.fs.mtx.Unlock()
	f.node.modTime = f.fs.now
}

// fileInfo describes an entry of an FS.
type fileInfo struct {
	// name is the last component of the entry's path.
	name string
	// size is the length of a file, or of the target of a link.
	size int64
	// mode is the type and permissions.
	mode fs.FileMode
	// modTime is the modification time.
	modTime time.Time
}

// Name returns the last component of the entry's path.
func (i *fileInfo) Name() string { return i.name }

// Size returns the length of a file, or of the target of a link.
func (i *fileInfo) Size() int64 { return i.size }

// Mode returns the type and permissions.
func (i *fileInfo) Mode() fs.FileMode { return i.mode }

// ModTime returns the modification time.
func (i *fileInfo) ModTime() time.Time { return i.modTime }

// IsDir reports whether the entry is a directory.
func (i *fileInfo) IsDir() bool { return i.mode.IsDir() }

// Sys returns nil: an entry has no identity on the device.
func (i *fileInfo) Sys() any { return nil }

// _ is a type assertion
var (
	_ billy.File  = (*file)(nil)
	_ fs.FileInfo = (*fileInfo)(nil)
)
