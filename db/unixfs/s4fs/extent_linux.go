//go:build linux

package unixfs_s4fs

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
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
	Inode        uint64
	FileOffset   uint64
	DiskOffset   uint64
	Length       uint32
	Flags        uint32
	PinGen       uint64
	ExpectedHash [32]byte
}

// KernelStats mirrors struct s4fs_stats in s4fs_proto.h.
type KernelStats struct {
	RingRequests        uint64
	RingReadPages       uint64
	DirectBioHits       uint64
	DirectBioBytes      uint64
	DirectBioHashErrors uint64
	ActiveExtents       uint64
}

// SetBackingFD binds backingFile (raw block device or local store file) to dev
// for in-kernel direct-bio reads with zero userspace round trips.
func SetBackingFD(dev, backingFile *os.File) error {
	// Pass the backing file descriptor to s4fs.ko via S4FS_IOC_SET_BACKING_FD.
	fd := int32(backingFile.Fd())                                                                            //nolint:gosec // Linux fd fits in int32
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, dev.Fd(), s4fsIocSetBackingFD, uintptr(unsafe.Pointer(&fd))) //nolint:gosec // fixed ioctl pointer
	if errno != 0 {
		return errno
	}
	return nil
}

// RegisterExtent installs a pinned local-block extent map into s4fs.ko.
func RegisterExtent(dev *os.File, ext ExtentMapping) error {
	// Issue S4FS_IOC_SET_EXTENT with the caller's pinned extent descriptor.
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, dev.Fd(), s4fsIocSetExtent, uintptr(unsafe.Pointer(&ext))) //nolint:gosec // fixed ioctl pointer
	if errno != 0 {
		return errno
	}
	return nil
}

// InvalidateExtents drops active kernel extent maps for targetIno (0 = all)
// before userspace releases a chunk pin for s4db compaction.
func InvalidateExtents(dev *os.File, targetIno uint64) error {
	// Issue S4FS_IOC_INVALIDATE_EXTENTS to fence compaction.
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, dev.Fd(), s4fsIocInvalidateExtents, uintptr(unsafe.Pointer(&targetIno))) //nolint:gosec // fixed ioctl pointer
	if errno != 0 {
		return errno
	}
	return nil
}

// ReadKernelStats queries s4fs.ko counters for ring vs direct-bio reads.
func ReadKernelStats(dev *os.File) (KernelStats, error) {
	// Issue S4FS_IOC_STATS into a zeroed KernelStats struct.
	var st KernelStats
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, dev.Fd(), s4fsIocStats, uintptr(unsafe.Pointer(&st))) //nolint:gosec // fixed ioctl pointer
	if errno != 0 {
		return KernelStats{}, errno
	}
	return st, nil
}
