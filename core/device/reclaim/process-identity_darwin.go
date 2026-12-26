//go:build darwin

package device_reclaim

import (
	"strconv"
	"syscall"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// CurrentBootID returns a boot identifier derived from macOS kern.boottime.
func CurrentBootID() (string, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return "", errors.Wrap(err, "read darwin kern.boottime")
	}
	return strconv.FormatInt(int64(tv.Sec), 10) + "." + strconv.FormatInt(int64(tv.Usec), 10), nil
}

// ProcessStartTime returns the process start timestamp in microseconds for pid.
// Returns syscall.ESRCH when pid does not exist.
func ProcessStartTime(pid int) (int64, error) {
	// Query the kernel kinfo_proc record for pid and return its start timestamp.
	if pid <= 0 {
		return 0, syscall.ESRCH
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if err == unix.ESRCH || err == unix.ENOENT {
			return 0, syscall.ESRCH
		}
		return 0, err
	}
	st := kp.Proc.P_starttime
	return int64(st.Sec)*1_000_000 + int64(st.Usec), nil
}
