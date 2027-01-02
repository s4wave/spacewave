// Package unixfs_s4fs implements the concurrent userspace server side of the
// high-performance read/write s4fs Linux kernel filesystem protocol modeled in
// S4FSProtocol.tla.
package unixfs_s4fs

// Op identifies an s4fs kernel-to-userspace filesystem operation.
type Op uint8

const (
	// OpLookup resolves a child name inside a parent directory inode.
	OpLookup Op = 1
	// OpGetAttr fetches inode attributes (mode, size, type).
	OpGetAttr Op = 2
	// OpReadDir lists entries inside a directory inode.
	OpReadDir Op = 3
	// OpReadPage reads a page/range from a regular file inode.
	OpReadPage Op = 4
	// OpWritePage flushes a dirty page/range to a regular file inode.
	OpWritePage Op = 5
	// OpFsync flushes and commits pending writes to durable storage.
	OpFsync Op = 6
	// OpCreate creates a regular file inside a directory inode.
	OpCreate Op = 7
	// OpMkdir creates a subdirectory inside a directory inode.
	OpMkdir Op = 8
	// OpUnlink removes a child entry from a directory inode.
	OpUnlink Op = 9
	// OpTruncate resizes a regular file inode.
	OpTruncate Op = 10
	// OpReadlink reads the target path of a symbolic link inode.
	OpReadlink Op = 11
	// OpRename moves a directory entry to a new parent and name.
	OpRename Op = 12
	// OpSymlink creates a symbolic link inside a directory inode.
	OpSymlink Op = 13
	// OpSetAttr stores permission bits or a modification time on an inode.
	OpSetAttr Op = 14
	// OpFlush stores the writes of one regular file inode the server still
	// buffers. The kernel sends it when a program closes a file it wrote.
	OpFlush Op = 15
)

// mutates reports whether the operation changes the tree.
func (o Op) mutates() bool {
	switch o {
	case OpWritePage, OpCreate, OpMkdir, OpUnlink, OpTruncate, OpRename, OpSymlink, OpSetAttr:
		return true
	default:
		return false
	}
}

const (
	// SetAttrMode marks Request.Mode as the permission bits OpSetAttr stores.
	SetAttrMode uint32 = 0x1
	// SetAttrMtime marks Request.Mtime as the modification time OpSetAttr stores.
	SetAttrMtime uint32 = 0x2
)

// ErrCode identifies an s4fs wire status returned to the kernel module.
type ErrCode int32

const (
	// ErrOK indicates the request succeeded.
	ErrOK ErrCode = 0
	// ErrNOENT indicates the requested name or inode does not exist.
	ErrNOENT ErrCode = 2
	// ErrIO indicates an I/O or disconnect failure.
	ErrIO ErrCode = 5
	// ErrEXIST indicates the target entry already exists.
	ErrEXIST ErrCode = 17
	// ErrXDEV indicates a rename the filesystem leaves to a copy.
	ErrXDEV ErrCode = 18
	// ErrNOTDIR indicates a directory operation was issued on a non-directory.
	ErrNOTDIR ErrCode = 20
	// ErrINVAL indicates an invalid request or stale session generation.
	ErrINVAL ErrCode = 22
	// ErrROFS indicates a mutating request was sent to a read-only mount.
	ErrROFS ErrCode = 30
	// ErrNOTEMPTY indicates a directory to remove or replace has entries.
	ErrNOTEMPTY ErrCode = 39
	// ErrSTALE indicates the inode or session generation is no longer valid.
	ErrSTALE ErrCode = 116
)

// RootInode is the fixed inode number of the mounted root directory.
const RootInode uint64 = 1
