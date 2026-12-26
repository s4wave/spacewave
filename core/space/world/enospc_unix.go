//go:build unix || js

package space_world

import (
	"errors"
	"syscall"
)

func isNoSpaceError(err error) bool {
	return errors.Is(err, syscall.ENOSPC)
}
