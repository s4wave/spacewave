package unixfs_scratch

import "io/fs"

// readLinkFS is an FS as an fs.ReadLinkFS.
type readLinkFS struct {
	// scratch is the filesystem to read.
	scratch *FS
}

// ReadLinkFS returns the filesystem as an fs.ReadLinkFS, which lists directories
// with ReadDir and opens only files.
func (f *FS) ReadLinkFS() fs.ReadLinkFS {
	return &readLinkFS{scratch: f}
}

// Open opens a file.
func (r *readLinkFS) Open(name string) (fs.File, error) {
	return r.scratch.Open(name)
}

// ReadDir lists a directory in the order of the names.
func (r *readLinkFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return r.scratch.ReadDir(name)
}

// Lstat describes an entry, which may be a symbolic link.
func (r *readLinkFS) Lstat(name string) (fs.FileInfo, error) {
	return r.scratch.Lstat(name)
}

// ReadLink returns the target of a link.
func (r *readLinkFS) ReadLink(name string) (string, error) {
	return r.scratch.Readlink(name)
}

// _ is a type assertion
var (
	_ fs.ReadLinkFS = (*readLinkFS)(nil)
	_ fs.ReadDirFS  = (*readLinkFS)(nil)
)
