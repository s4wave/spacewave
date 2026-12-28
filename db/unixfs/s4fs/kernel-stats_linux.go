//go:build linux

package unixfs_s4fs

import (
	"os"
	"unsafe"
)

// KernelStats mirrors struct s4fs_stats in s4fs_proto.h.
type KernelStats struct {
	// RingRequests counts requests dispatched over the kernel ring.
	RingRequests uint64
	// RingReadPages counts pages read through the kernel ring.
	RingReadPages uint64
	// DirectBioHits counts reads served directly via backing bio.
	DirectBioHits uint64
	// DirectBioBytes counts bytes served directly via backing bio.
	DirectBioBytes uint64
	// DirectBioHashErrors counts hash mismatches detected on direct-bio reads.
	DirectBioHashErrors uint64
	// ActiveExtents is the number of installed kernel extent mappings.
	ActiveExtents uint64
}

// ReadKernelStats queries s4fs.ko counters for ring vs direct-bio reads.
func ReadKernelStats(dev *os.File) (KernelStats, error) {
	// Issue S4FS_IOC_STATS into a zeroed KernelStats struct.
	var st KernelStats
	if err := deviceIoctl(dev, s4fsIocStats, unsafe.Pointer(&st)); err != nil { //nolint:gosec // fixed ioctl pointer
		return KernelStats{}, err
	}
	return st, nil
}
