package space_backup_browse

import (
	"io/fs"
	"time"
)

// UnixFSEntry describes one directory entry inside a UnixFS World object.
type UnixFSEntry struct {
	// Name is the entry base name within its directory.
	Name string
	// Mode is the Unix file mode including type and permission bits.
	Mode fs.FileMode
	// Size is the file byte size (0 for directories).
	Size uint64
	// ModTime is the entry modification timestamp.
	ModTime time.Time
	// IsDir reports whether the entry is a directory.
	IsDir bool
	// IsSymlink reports whether the entry is a symbolic link.
	IsSymlink bool
	// LinkTarget is the symlink destination when IsSymlink is true.
	LinkTarget string
}
