//go:build !unix && !js

package wasivm_plugin

import (
	"os"

	"github.com/pkg/errors"
)

// checkPrivateDir returns an error unless dir is a directory and not a
// symbolic link. The plugin state directory sits in the user's profile, whose
// access control list keeps other users out.
func checkPrivateDir(dir string) error {
	// Lstat so a symbolic link is seen as itself, not as its target.
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.Errorf("compile cache %s is not a directory", dir)
	}
	return nil
}
