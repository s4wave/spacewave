package os_container

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

const (
	// cgroupRoot is the cgroup v2 mountpoint.
	cgroupRoot = "/sys/fs/cgroup"
	// DefaultCgroupParent holds the cgroup of every container that names no
	// parent. It sits beside the daemon's own cgroup because a cgroup that has
	// processes cannot give its children memory limits.
	DefaultCgroupParent = cgroupRoot + "/spacewave-sandbox"
	// cgroupCPUPeriodUsec is the cpu.max period in microseconds.
	cgroupCPUPeriodUsec = 100_000
	// cgroupMinCPUQuotaUsec is the smallest cpu.max quota the kernel accepts.
	cgroupMinCPUQuotaUsec = 1_000
	// cgroupMaxCPUQuotaUsec is the largest cpu.max quota the kernel accepts.
	cgroupMaxCPUQuotaUsec = 1<<44 - 1
)

// ValidateSandboxCgroupPath reports an error unless p is empty or a clean path
// strictly below DefaultCgroupParent. A sandbox spec comes from a Space, so it
// must not choose a cgroup that belongs to the host.
func ValidateSandboxCgroupPath(p string) error {
	if p != "" && (path.Clean(p) != p || !strings.HasPrefix(p, DefaultCgroupParent+"/")) {
		return errors.New("container: cgroup path must be below " + DefaultCgroupParent + ": " + p)
	}
	return nil
}

// cpuMax formats milliCPU thousandths of a core as a cpu.max value, clamped to
// the quotas the kernel accepts.
func cpuMax(milliCPU uint64) string {
	const usecPerMilliCPU = cgroupCPUPeriodUsec / 1000
	quota := min(milliCPU, cgroupMaxCPUQuotaUsec/usecPerMilliCPU) * usecPerMilliCPU
	return strconv.FormatUint(max(quota, cgroupMinCPUQuotaUsec), 10) + " " + strconv.Itoa(cgroupCPUPeriodUsec)
}

// cgroupName maps a container name to one path element.
func cgroupName(name string) string {
	return strings.NewReplacer("/", "_", "\x00", "_").Replace(name)
}
