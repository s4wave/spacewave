//go:build !linux

package unixfs_s4fs

import (
	"context"
	"os"
)

// tryServeRing is unsupported outside Linux; callers fall back to char I/O.
func tryServeRing(_ context.Context, _ *os.File, _ *Server) (bool, error) {
	return false, nil
}
