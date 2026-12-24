//go:build !linux

package unixfs_s4fs

import (
	"context"
	"errors"
	"os"
)

// ServeOpenDevice is only supported on Linux.
func ServeOpenDevice(context.Context, *os.File, *Server) error {
	return errors.New("s4fs: linux only")
}
