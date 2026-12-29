package unixfs_sync

import (
	"io/fs"
	"os"
	"time"

	"github.com/go-git/go-billy/v6"
)

// rootChtimesFS adds file time, permission, and extended attribute changes to
// a Billy disk filesystem without leaving its root directory.
type rootChtimesFS struct {
	// Filesystem is the disk filesystem all other operations go to.
	billy.Filesystem
	// root is the disk directory the filesystem is rooted at.
	root *os.Root
	// outPath is the absolute or cleaned root directory path for xattr writes.
	outPath string
}

// Chtimes changes the access and modification times of the named file.
func (f *rootChtimesFS) Chtimes(name string, atime, mtime time.Time) error {
	return f.root.Chtimes(name, atime, mtime)
}

// SetPerm changes the permission bits of the named disk file or directory.
func (f *rootChtimesFS) SetPerm(name string, mode fs.FileMode) error {
	return f.root.Chmod(name, mode)
}

// _ is a type assertion
var (
	_ modTimeSetter = (*rootChtimesFS)(nil)
	_ permSetter    = (*rootChtimesFS)(nil)
	_ xattrSetter   = (*rootChtimesFS)(nil)
)
