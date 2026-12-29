//go:build (!unix && !windows) || plan9

package npm

import (
	"errors"
	"os"
)

var errInstallLockUnsupported = errors.New("install lock: unsupported platform")

func (l *installLock) tryLock() (bool, error) {
	return false, errInstallLockUnsupported
}

func (l *installLock) Unlock() error {
	return errInstallLockUnsupported
}

// isReadOnlyCacheError reports whether err indicates a permission refusal when
// creating an install lock file.
func isReadOnlyCacheError(err error) bool {
	return errors.Is(err, os.ErrPermission)
}
