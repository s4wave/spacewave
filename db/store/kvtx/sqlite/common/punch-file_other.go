//go:build !linux

package common

import (
	"errors"
	"os"
)

// punchFile is unsupported here.
func punchFile(*os.File, int64, int64) error {
	return errors.ErrUnsupported
}

// nextData is unsupported here.
func nextData(*os.File, int64) (start, end int64, ok bool, err error) {
	return 0, 0, false, errors.ErrUnsupported
}
