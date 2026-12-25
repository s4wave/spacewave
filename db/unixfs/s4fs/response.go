package unixfs_s4fs

import (
	"io/fs"
	"time"
)

// Response is the reply for one s4fs Request.
type Response struct {
	// ID matches Request.ID.
	ID uint64
	// Gen matches Request.Gen.
	Gen uint64
	// Err is ErrOK on success or an s4fs ErrCode on failure.
	Err ErrCode
	// Cacheable reports whether the kernel may cache the result in its page cache.
	// Matches S4FSProtocol.tla: true only on verified ErrOK responses.
	Cacheable bool
	// Inode is the resolved child inode for OpLookup, or target inode for OpGetAttr.
	Inode uint64
	// Mode is the file permission/type mode for OpLookup and OpGetAttr.
	Mode fs.FileMode
	// Size is the file byte length for OpLookup and OpGetAttr.
	Size uint64
	// Lost is how many accepted writes of the inode the server could not store. It
	// is set for OpLookup, OpCreate, OpWritePage, OpFsync and OpFlush. The kernel
	// compares later counts with the one it learned the inode with.
	Lost uint64
	// Mtime is the modification time for OpLookup and OpGetAttr.
	Mtime time.Time
	// Version names the content of the inode the reply describes. Equal versions
	// mean equal content, and a directory's version covers its whole subtree.
	// Zero means unknown and matches nothing.
	Version uint64
	// ParentVersion is the version of the directory an OpLookup read, from the
	// same snapshot as the entry. A reply of ErrNOENT carries it too.
	ParentVersion uint64
	// Entries holds directory listings for OpReadDir, after Request.Name. The
	// encoder sends as many as fit and tells the kernel when it left some out.
	Entries []Dirent
	// Data holds the verified page bytes for OpReadPage.
	Data []byte
}
