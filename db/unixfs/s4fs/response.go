package unixfs_s4fs

import "io/fs"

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
	// Entries holds directory listings for OpReadDir.
	Entries []Dirent
	// Data holds the verified page bytes for OpReadPage.
	Data []byte
}
