//go:build unix

package fuse

import (
	"context"
	"errors"
	"syscall"

	"github.com/s4wave/spacewave/db/tx"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// UnixfsErrorToSyscall converts a unixfs error to a syscall error.
// Returns EIO if the error is not recognized.
func UnixfsErrorToSyscall(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return syscall.EINTR
	case errors.Is(err, tx.ErrNotWrite):
		return syscall.EROFS
	case errors.Is(err, unixfs_errors.ErrReadOnly):
		return syscall.EROFS
	case errors.Is(err, unixfs_errors.ErrExist):
		return syscall.EEXIST
	case errors.Is(err, unixfs_errors.ErrNotExist):
		return syscall.ENOENT
	case errors.Is(err, unixfs_errors.ErrReleased):
		return syscall.EBADF
	case errors.Is(err, unixfs_errors.ErrClosed):
		return syscall.EBADF
	case errors.Is(err, unixfs_errors.ErrNotFile):
		return syscall.EINVAL
	case errors.Is(err, unixfs_errors.ErrNotDirectory):
		return syscall.ENOTDIR
	case errors.Is(err, unixfs_errors.ErrNotEmpty):
		return syscall.ENOTEMPTY
	case errors.Is(err, unixfs_errors.ErrCrossFsRename):
		return syscall.EXDEV
	case errors.Is(err, unixfs_errors.ErrOutOfBounds):
		return syscall.ERANGE
	case errors.Is(err, unixfs_errors.ErrEmptyPath):
		return syscall.EINVAL
	case errors.Is(err, unixfs_errors.ErrInodeUnresolvable):
		fallthrough
	default:
		return syscall.EIO
	}
}
