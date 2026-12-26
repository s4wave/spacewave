//go:build windows

package space_world

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// isNoSpaceError reports whether err is or wraps a failure of this device's
// full disk.
func isNoSpaceError(err error) bool {
	return errors.Is(err, windows.ERROR_DISK_FULL) ||
		errors.Is(err, windows.ERROR_HANDLE_DISK_FULL) ||
		errors.Is(err, syscall.ENOSPC)
}
