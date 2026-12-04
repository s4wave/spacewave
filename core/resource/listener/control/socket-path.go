//go:build !js

package control

import (
	"syscall"

	"github.com/pkg/errors"
)

// MaxSocketPathLen is the longest Unix socket path this platform can bind or
// dial: sun_path holds the path and its terminating NUL, so 107 bytes on Linux
// and Windows and 103 on macOS and the BSDs.
const MaxSocketPathLen = len(syscall.RawSockaddrUnix{}.Path) - 1

// CheckSocketPath refuses a socket path longer than MaxSocketPathLen with an
// error that names the path, its length and the limit. The kernel reports the
// same failure only as EINVAL from bind or connect.
func CheckSocketPath(path string) error {
	if len(path) <= MaxSocketPathLen {
		return nil
	}
	return errors.Errorf(
		"socket path %s is %d bytes, over the %d-byte Unix socket limit; choose a shorter --state-path or socket path",
		path, len(path), MaxSocketPathLen,
	)
}
