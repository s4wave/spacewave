package os_container

import (
	"strconv"
	"strings"
)

const (
	// cgroupCPUPeriodUsec is the cpu.max period in microseconds.
	cgroupCPUPeriodUsec = 100_000
	// cgroupMinCPUQuotaUsec is the smallest cpu.max quota the kernel accepts.
	cgroupMinCPUQuotaUsec = 1_000
)

// cpuMax formats milliCPU thousandths of a core as a cpu.max value.
func cpuMax(milliCPU uint64) string {
	quota := max(milliCPU*(cgroupCPUPeriodUsec/1000), cgroupMinCPUQuotaUsec)
	return strconv.FormatUint(quota, 10) + " " + strconv.Itoa(cgroupCPUPeriodUsec)
}

// cgroupName maps a container name to one path element.
func cgroupName(name string) string {
	return strings.NewReplacer("/", "_", "\x00", "_").Replace(name)
}
