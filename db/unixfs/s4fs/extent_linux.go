//go:build linux

package unixfs_s4fs

import (
	"os"
	"unsafe"
)

const (
	// s4fsIocSetBackingFD is _IOW('S', 3, __s32).
	s4fsIocSetBackingFD = 0x40045303
	// s4fsIocSetExtent is _IOW('S', 4, struct s4fs_extent_arg).
	s4fsIocSetExtent = 0x40485304
	// s4fsIocInvalidateExtents is _IOW('S', 5, __u64).
	s4fsIocInvalidateExtents = 0x40085305
	// s4fsIocStats is _IOR('S', 6, struct s4fs_stats).
	s4fsIocStats = 0x80305306

	// ExtentFlagVerifySHA256 matches S4FS_EXTENT_FLAG_VERIFY_SHA256.
	ExtentFlagVerifySHA256 uint32 = 0x1
)

// ExtentMapping mirrors struct s4fs_extent_arg in s4fs_proto.h.
type ExtentMapping struct {
	// Inode identifies the target inode number.
	Inode uint64
	// FileOffset is the byte offset inside the file.
	FileOffset uint64
	// DiskOffset is the byte offset on the backing store.
	DiskOffset uint64
	// Length is the extent length in bytes.
	Length uint32
	// Flags holds extent behavior flags such as verification mode.
	Flags uint32
	// PinGen records the pin generation guarding the extent.
	PinGen uint64
	// ExpectedHash holds the expected SHA-256 digest when verification is enabled.
	ExpectedHash [32]byte
}

// SetBackingFD binds backingFile (raw block device or local store file) to dev
// for in-kernel direct-bio reads with zero userspace round trips.
func SetBackingFD(dev, backingFile *os.File) error {
	// Pass the backing file descriptor to s4fs.ko via S4FS_IOC_SET_BACKING_FD.
	return withDeviceFD(backingFile, func(backing int) error {
		fd := int32(backing)                                              //nolint:gosec // Linux fd fits in int32
		return deviceIoctl(dev, s4fsIocSetBackingFD, unsafe.Pointer(&fd)) //nolint:gosec // fixed ioctl pointer
	})
}

// RegisterExtent installs a pinned local-block extent map into s4fs.ko.
func RegisterExtent(dev *os.File, ext ExtentMapping) error {
	// Issue S4FS_IOC_SET_EXTENT with the caller's pinned extent descriptor.
	return deviceIoctl(dev, s4fsIocSetExtent, unsafe.Pointer(&ext)) //nolint:gosec // fixed ioctl pointer
}

// InvalidateExtents drops active kernel extent maps for targetIno (0 = all)
// before userspace releases a chunk pin for s4db compaction.
func InvalidateExtents(dev *os.File, targetIno uint64) error {
	// Issue S4FS_IOC_INVALIDATE_EXTENTS to fence compaction.
	return deviceIoctl(dev, s4fsIocInvalidateExtents, unsafe.Pointer(&targetIno)) //nolint:gosec // fixed ioctl pointer
}
