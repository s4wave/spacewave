//go:build !linux

package unixfs_s4fs

import (
	"errors"
	"os"
)

// ExtentFlagVerifySHA256 matches S4FS_EXTENT_FLAG_VERIFY_SHA256.
const ExtentFlagVerifySHA256 uint32 = 0x1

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

// SetBackingFD is only supported on Linux.
func SetBackingFD(_, _ *os.File) error { return errors.New("s4fs: linux only") }

// RegisterExtent is only supported on Linux.
func RegisterExtent(_ *os.File, _ ExtentMapping) error { return errors.New("s4fs: linux only") }

// InvalidateExtents is only supported on Linux.
func InvalidateExtents(_ *os.File, _ uint64) error { return errors.New("s4fs: linux only") }

// ReadKernelStats is only supported on Linux.
func ReadKernelStats(_ *os.File) (KernelStats, error) {
	return KernelStats{}, errors.New("s4fs: linux only")
}
