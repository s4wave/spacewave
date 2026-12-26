//go:build darwin

package device_reclaim

import (
	"syscall"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// CurrentBootID returns kern.bootsessionuuid, which macOS chooses once per boot.
// kern.boottime does not identify a boot, since setting the clock moves it.
func CurrentBootID() (string, error) {
	// Read the UUID and require one.
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", errors.Wrap(err, "read darwin kern.bootsessionuuid")
	}
	if id == "" {
		return "", errors.New("darwin kern.bootsessionuuid is empty")
	}
	return id, nil
}

// ProcessStartTime returns the process start timestamp in microseconds for pid.
// Returns syscall.ESRCH when pid does not exist.
func ProcessStartTime(pid int) (int64, error) {
	// Query the kernel kinfo_proc record. The sysctl succeeds with no data for a
	// missing process, which x/sys reports as EIO. Confirm it with a null signal.
	if pid <= 0 {
		return 0, syscall.ESRCH
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		if errors.Is(err, unix.EIO) && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return 0, syscall.ESRCH
		}
		return 0, err
	}

	// Combine the seconds and microseconds of the start time.
	st := kp.Proc.P_starttime
	return int64(st.Sec)*1_000_000 + int64(st.Usec), nil
}
