package unixfs_s4fs

import "io/fs"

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
	// Name is the child basename for lookup, create, mkdir, or unlink.
	Name string
	// Offset is the byte offset for read/write or new size for truncate.
	Offset int64
	// Size is the requested byte length for OpReadPage.
	Size uint32
	// Mode holds permission bits for OpCreate or OpMkdir.
	Mode fs.FileMode
	// Data holds the write payload for OpWritePage.
	Data []byte
}
