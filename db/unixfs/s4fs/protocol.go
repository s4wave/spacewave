// Package unixfs_s4fs implements the concurrent userspace server side of the
// s4fs Linux kernel filesystem protocol modeled in S4FSProtocol.tla.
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
	// OpReadPage reads an immutable page/range from a regular file inode.
	OpReadPage Op = 4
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
	// ErrNOTDIR indicates a directory operation was issued on a non-directory.
	ErrNOTDIR ErrCode = 20
	// ErrINVAL indicates an invalid request or stale session generation.
	ErrINVAL ErrCode = 22
	// ErrSTALE indicates the inode or session generation is no longer valid.
	ErrSTALE ErrCode = 116
)

// RootInode is the fixed inode number of the mounted root directory.
const RootInode uint64 = 1
