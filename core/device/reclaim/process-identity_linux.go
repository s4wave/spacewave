//go:build linux

package device_reclaim

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/pkg/errors"
)

// CurrentBootID returns the Linux kernel's unique boot identifier from
// /proc/sys/kernel/random/boot_id.
func CurrentBootID() (string, error) {
	// Read and trim the kernel boot UUID from procfs.
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", errors.Wrap(err, "read linux boot_id")
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("linux boot_id is empty")
	}
	return id, nil
}

// ProcessStartTime reads field 22 (starttime in clock ticks since boot) from
// /proc/<pid>/stat. Returns syscall.ESRCH when pid does not exist.
func ProcessStartTime(pid int) (int64, error) {
	// Read /proc/<pid>/stat and translate missing files to ESRCH.
	if pid <= 0 {
		return 0, syscall.ESRCH
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		if os.IsNotExist(err) {
			return 0, syscall.ESRCH
		}
		return 0, err
	}

	// Skip field 2 (comm), which may contain spaces or parentheses, by finding ')'.
	raw := string(data)
	closeParen := strings.LastIndexByte(raw, ')')
	if closeParen < 0 || closeParen+2 >= len(raw) {
		return 0, errors.New("malformed /proc/pid/stat")
	}

	// Parse field 22 (starttime in clock ticks since boot), at index 19 after comm.
	fields := strings.Fields(raw[closeParen+2:])
	if len(fields) <= 19 {
		return 0, errors.New("truncated /proc/pid/stat")
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return 0, errors.Wrap(err, "parse process starttime")
	}
	return ticks, nil
}
