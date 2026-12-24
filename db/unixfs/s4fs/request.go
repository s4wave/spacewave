package unixfs_s4fs

import (
	"io/fs"
	"time"
)

// Request is one concurrent request submitted by the s4fs kernel module.
type Request struct {
	// ID uniquely identifies the in-flight request slot.
	ID uint64
	// Gen is the session generation that owns this request.
	Gen uint64
	// Op selects the filesystem operation.
	Op Op
	// Inode identifies the target directory or file inode.
	Inode uint64
	// Name is the child basename for lookup, create, mkdir, symlink, or unlink,
	// or the name a readdir continues after, empty to start at the first.
	Name string
	// Offset is the byte offset for read/write, the new size for truncate, or the
	// new parent inode for rename.
	Offset int64
	// Size is the requested byte length for OpReadPage, or the SetAttr flags for
	// OpSetAttr.
	Size uint32
	// Mode holds permission bits for OpCreate, OpMkdir or OpSetAttr.
	Mode fs.FileMode
	// Mtime is the modification time a mutating operation stores, or zero for the
	// server's current time.
	Mtime time.Time
	// Data holds the write payload for OpWritePage, the new name for OpRename, or
	// the link target for OpSymlink.
	Data []byte
}

// modTime returns the time the operation stores.
func (r *Request) modTime() time.Time {
	if r.Mtime.IsZero() {
		return time.Now()
	}
	return r.Mtime
}
