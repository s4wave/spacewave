//go:build !linux

package packtable

import (
	"errors"
	"os"
)

// openPrivate reports that the platform keeps no table in a file.
func openPrivate(string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}

// reserve reports that the platform keeps no table in a file.
func reserve(*os.File, int64, int64) error {
	return errors.ErrUnsupported
}

// mapFile reports that the platform keeps no table in a file.
func mapFile(*os.File, int64, int64) ([]byte, error) {
	return nil, errors.ErrUnsupported
}

// unmapFile has no mapping to end.
func unmapFile([]byte) error {
	return nil
}

// bootID reports that the platform keeps no table in a file.
func bootID() (string, error) {
	return "", errors.ErrUnsupported
}
