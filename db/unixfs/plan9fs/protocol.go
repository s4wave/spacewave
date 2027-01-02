// Package plan9fs implements a 9p2000.L filesystem server binding to
// hydra's FSCursor/FSHandle interfaces.
package plan9fs

// 9p2000.L message types.
const (
	// TLERROR is not sent by clients but used for RLERROR responses.
	TLERROR = 6
	// RLERROR is the Linux error response message type.
	RLERROR = 7
	// TSTATFS requests filesystem statistics.
	TSTATFS = 8
	// RSTATFS returns filesystem statistics.
	RSTATFS = 9
	// TLOPEN requests opening a file with Linux flags.
	TLOPEN = 12
	// RLOPEN returns the opened file QID and IO unit.
	RLOPEN = 13
	// TLCREATE requests creating and opening a file.
	TLCREATE = 14
	// RLCREATE returns the created file QID and IO unit.
	RLCREATE = 15
	// TSYMLINK requests creating a symbolic link.
	TSYMLINK = 16
	// RSYMLINK returns the symbolic link QID.
	RSYMLINK = 17
	// TMKNOD requests creating a special file node.
	TMKNOD = 18
	// RMKNOD returns the created node QID.
	RMKNOD = 19
	// TREADLINK requests the target of a symbolic link.
	TREADLINK = 22
	// RREADLINK returns the symbolic link target.
	RREADLINK = 23
	// TGETATTR requests file attributes matching a mask.
	TGETATTR = 24
	// RGETATTR returns file attributes matching a mask.
	RGETATTR = 25
	// TSETATTR requests updating file attributes.
	TSETATTR = 26
	// RSETATTR acknowledges an attribute update.
	RSETATTR = 27
	// TXATTRWALK requests walking extended attributes.
	TXATTRWALK = 30
	// RXATTRWALK returns the extended attribute size.
	RXATTRWALK = 31
	// TXATTRCREATE requests creating an extended attribute.
	TXATTRCREATE = 32
	// RXATTRCREATE acknowledges extended attribute creation.
	RXATTRCREATE = 33
	// TREADDIR requests directory entries.
	TREADDIR = 40
	// RREADDIR returns directory entries.
	RREADDIR = 41
	// TFSYNC requests flushing a file to storage.
	TFSYNC = 50
	// RFSYNC acknowledges a file sync.
	RFSYNC = 51
	// TLOCK requests acquiring or releasing a lock.
	TLOCK = 52
	// RLOCK returns the lock status.
	RLOCK = 53
	// TGETLOCK requests testing a file lock.
	TGETLOCK = 54
	// RGETLOCK returns conflicting lock information.
	RGETLOCK = 55
	// TLINK requests creating a hard link.
	TLINK = 70
	// RLINK acknowledges hard link creation.
	RLINK = 71
	// TMKDIR requests creating a directory.
	TMKDIR = 72
	// RMKDIR returns the created directory QID.
	RMKDIR = 73
	// TRENAMEAT requests renaming a directory entry.
	TRENAMEAT = 74
	// RRENAMEAT acknowledges a rename operation.
	RRENAMEAT = 75
	// TUNLINKAT requests removing a directory entry.
	TUNLINKAT = 76
	// RUNLINKAT acknowledges entry removal.
	RUNLINKAT = 77
	// TVERSION negotiates protocol version and message size.
	TVERSION = 100
	// RVERSION returns negotiated version and message size.
	RVERSION = 101
	// TAUTH requests an authentication fid.
	TAUTH = 102
	// RAUTH returns the authentication QID.
	RAUTH = 103
	// TATTACH mounts the filesystem root for a fid.
	TATTACH = 104
	// RATTACH returns the root directory QID.
	RATTACH = 105
	// TFLUSH cancels a pending request tag.
	TFLUSH = 108
	// RFLUSH acknowledges request cancellation.
	RFLUSH = 109
	// TWALK traverses path elements from a fid.
	TWALK = 110
	// RWALK returns QIDs for traversed elements.
	RWALK = 111
	// TREAD requests reading bytes from a fid.
	TREAD = 116
	// RREAD returns bytes read from a fid.
	RREAD = 117
	// TWRITE requests writing bytes to a fid.
	TWRITE = 118
	// RWRITE returns the number of bytes written.
	RWRITE = 119
	// TCLUNK releases a fid reference.
	TCLUNK = 120
	// RCLUNK acknowledges releasing a fid.
	RCLUNK = 121
	// TREMOVE removes a file and clunks its fid.
	TREMOVE = 122
	// RREMOVE acknowledges removing a file.
	RREMOVE = 123
)

// QID type flags.
const (
	// QidDir marks a directory QID.
	QidDir = 0x80
	// QidAppend marks an append-only file QID.
	QidAppend = 0x40
	// QidExcl marks an exclusive-use file QID.
	QidExcl = 0x20
	// QidAuth marks an authentication file QID.
	QidAuth = 0x08
	// QidTmpFile marks a temporary file QID.
	QidTmpFile = 0x04
	// QidSymlink marks a symbolic link QID.
	QidSymlink = 0x02
	// QidFile marks a regular file QID.
	QidFile = 0x00
)

// QID is a 13-byte unique file identifier.
type QID struct {
	// Type identifies the file kind flags.
	Type uint8
	// Version tracks modifications to the file.
	Version uint32
	// Path uniquely identifies the file on the server.
	Path uint64
}

// 9p2000.L open flags.
const (
	// P9DotlRdonly opens a file read-only.
	P9DotlRdonly = 0x00000
	// P9DotlWronly opens a file write-only.
	P9DotlWronly = 0x00001
	// P9DotlRdwr opens a file for reading and writing.
	P9DotlRdwr = 0x00002
	// P9DotlCreate creates a file if it does not exist.
	P9DotlCreate = 0x00040
	// P9DotlExcl requires exclusive creation with P9DotlCreate.
	P9DotlExcl = 0x00080
	// P9DotlNoctty prevents assigning a controlling terminal.
	P9DotlNoctty = 0x00100
	// P9DotlTrunc truncates an existing file on open.
	P9DotlTrunc = 0x00200
	// P9DotlAppend appends writes to the end of the file.
	P9DotlAppend = 0x00400
)

// GETATTR request mask bits.
const (
	// GetattrMode selects the file mode attribute.
	GetattrMode = 0x00000001
	// GetattrNlink selects the link count attribute.
	GetattrNlink = 0x00000002
	// GetattrUid selects the owner user ID attribute.
	GetattrUid = 0x00000004
	// GetattrGid selects the owner group ID attribute.
	GetattrGid = 0x00000008
	// GetattrRdev selects the device ID attribute.
	GetattrRdev = 0x00000010
	// GetattrAtime selects the access time attribute.
	GetattrAtime = 0x00000020
	// GetattrMtime selects the modification time attribute.
	GetattrMtime = 0x00000040
	// GetattrCtime selects the status change time attribute.
	GetattrCtime = 0x00000080
	// GetattrIno selects the inode number attribute.
	GetattrIno = 0x00000100
	// GetattrSize selects the file size attribute.
	GetattrSize = 0x00000200
	// GetattrBlocks selects the allocated block count attribute.
	GetattrBlocks = 0x00000400
	// GetattrBtime selects the birth time attribute.
	GetattrBtime = 0x00000800
	// GetattrGen selects the inode generation attribute.
	GetattrGen = 0x00001000
	// GetattrDataVersion selects the data version attribute.
	GetattrDataVersion = 0x00002000
	// GetattrAll selects all supported GETATTR fields.
	GetattrAll = 0x00003fff
	// GetattrBasic selects the standard GETATTR fields.
	GetattrBasic = 0x000007ff
)

// SETATTR request mask bits.
const (
	// SetattrMode updates the file mode.
	SetattrMode = 0x00000001
	// SetattrUid updates the owner user ID.
	SetattrUid = 0x00000002
	// SetattrGid updates the owner group ID.
	SetattrGid = 0x00000004
	// SetattrSize updates the file size.
	SetattrSize = 0x00000008
	// SetattrAtime updates the access time.
	SetattrAtime = 0x00000010
	// SetattrMtime updates the modification time.
	SetattrMtime = 0x00000020
	// SetattrCtime updates the status change time.
	SetattrCtime = 0x00000040
	// SetattrAtimeSet sets access time to the supplied value.
	SetattrAtimeSet = 0x00000100
	// SetattrMtimeSet sets modification time to the supplied value.
	SetattrMtimeSet = 0x00000200
)

// LOCK types.
const (
	// LockTypeRdlck requests a shared read lock.
	LockTypeRdlck = 0
	// LockTypeWrlck requests an exclusive write lock.
	LockTypeWrlck = 1
	// LockTypeUnlck releases a held lock.
	LockTypeUnlck = 2
)

// LOCK status codes.
const (
	// LockSuccess indicates the lock request succeeded.
	LockSuccess = 0
	// LockBlocked indicates the lock is held by another owner.
	LockBlocked = 1
	// LockError indicates the lock request failed.
	LockError = 2
	// LockGrace indicates the server is in its grace period.
	LockGrace = 3
)

// UNLINKAT flags.
const (
	// AtRemovedir removes a directory instead of a file.
	AtRemovedir = 0x200
)

// Linux errno values (own definitions for WASM compatibility).
const (
	// EPERM reports operation not permitted.
	EPERM = 1
	// ENOENT reports no such file or directory.
	ENOENT = 2
	// EINTR reports an interrupted system call.
	EINTR = 4
	// EIO reports an input/output error.
	EIO = 5
	// EBADF reports a bad file descriptor.
	EBADF = 9
	// ENOMEM reports insufficient memory.
	ENOMEM = 12
	// EACCES reports permission denied.
	EACCES = 13
	// EEXIST reports the target already exists.
	EEXIST = 17
	// EXDEV reports a rename that must be done as a copy.
	EXDEV = 18
	// ENOTDIR reports a non-directory path component.
	ENOTDIR = 20
	// EINVAL reports an invalid argument.
	EINVAL = 22
	// ENOSPC reports no space left on device.
	ENOSPC = 28
	// ERANGE reports a result out of range.
	ERANGE = 34
	// ENOSYS reports an unimplemented operation.
	ENOSYS = 38
	// ENOTEMPTY reports a non-empty directory.
	ENOTEMPTY = 39
	// ENOTSUP reports an unsupported operation.
	ENOTSUP = 95
	// EROFS reports a read-only filesystem.
	EROFS = 30
)

// headerSize is the size of the 9p message header.
const headerSize = 7

// maxWalkNames is the maximum number of names in a TWALK.
const maxWalkNames = 16

// defaultMsize is the default maximum message size.
const defaultMsize = 65536

// versionString is the 9p2000.L protocol version.
const versionString = "9P2000.L"
