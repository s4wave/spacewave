package unixfs_s4fs

// Dirent describes one directory entry returned by OpReadDir.
type Dirent struct {
	// Name is the entry basename.
	Name string
	// IsDir reports whether the entry is a directory.
	IsDir bool
	// IsFile reports whether the entry is a regular file.
	IsFile bool
	// IsSymlink reports whether the entry is a symbolic link.
	IsSymlink bool
}
