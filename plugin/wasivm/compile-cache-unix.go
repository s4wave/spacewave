//go:build unix && !js

package wasivm_plugin

import (
	"os"
	"syscall"

	"github.com/pkg/errors"
)

// checkPrivateDir returns an error unless dir is a directory, not a symbolic
// link, owned by this user and closed to every other user.
func checkPrivateDir(dir string) error {
	// Lstat so a symbolic link is seen as itself, not as its target.
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.Errorf("compile cache %s is not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return errors.Errorf("compile cache %s is open to other users (mode %o)", dir, perm)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return errors.Errorf("compile cache %s is owned by user %d", dir, st.Uid)
	}
	return nil
}
