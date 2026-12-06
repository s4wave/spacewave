package unixfs_s4fs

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
	// Name is the child basename for OpLookup.
	Name string
	// Offset is the byte offset for OpReadPage.
	Offset int64
	// Size is the requested byte length for OpReadPage.
	Size uint32
}
