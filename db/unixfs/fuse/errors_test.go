//go:build unix

package fuse

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/tx"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TestUnixfsErrorToSyscall verifies direct, wrapped, and remote sentinel error mappings.
func TestUnixfsErrorToSyscall(t *testing.T) {
	// Check every mapped sentinel both directly and when wrapped.
	cases := []struct {
		name string
		err  error
		want error
	}{
		{name: "context canceled", err: context.Canceled, want: syscall.EINTR},
		{name: "tx not write", err: tx.ErrNotWrite, want: syscall.EROFS},
		{name: "read only", err: unixfs_errors.ErrReadOnly, want: syscall.EROFS},
		{name: "exist", err: unixfs_errors.ErrExist, want: syscall.EEXIST},
		{name: "not exist", err: unixfs_errors.ErrNotExist, want: syscall.ENOENT},
		{name: "released", err: unixfs_errors.ErrReleased, want: syscall.EBADF},
		{name: "closed", err: unixfs_errors.ErrClosed, want: syscall.EBADF},
		{name: "not file", err: unixfs_errors.ErrNotFile, want: syscall.EINVAL},
		{name: "not directory", err: unixfs_errors.ErrNotDirectory, want: syscall.ENOTDIR},
		{name: "cross-fs rename", err: unixfs_errors.ErrCrossFsRename, want: syscall.EXDEV},
		{name: "out of bounds", err: unixfs_errors.ErrOutOfBounds, want: syscall.ERANGE},
		{name: "empty path", err: unixfs_errors.ErrEmptyPath, want: syscall.EINVAL},
		{name: "inode unresolvable", err: unixfs_errors.ErrInodeUnresolvable, want: syscall.EIO},
		{name: "unknown", err: errors.New("unexpected failure"), want: syscall.EIO},
	}
	for _, tc := range cases {
		if got := UnixfsErrorToSyscall(tc.err); got != tc.want {
			t.Errorf("%s (direct): got %v, want %v", tc.name, got, tc.want)
		}
		wrapped := fmt.Errorf("fuse op failed: %w", tc.err)
		if got := UnixfsErrorToSyscall(wrapped); got != tc.want {
			t.Errorf("%s (wrapped): got %v, want %v", tc.name, got, tc.want)
		}
	}

	// Check remote RPC errors carrying starpc error codes preserve their syscall mapping.
	remoteTxNotWrite := srpc.RemoteErrorOf(fmt.Errorf("remote tx: %w", tx.ErrNotWrite))
	if got := UnixfsErrorToSyscall(remoteTxNotWrite); got != syscall.EROFS {
		t.Errorf("remote tx not write: got %v, want %v", got, syscall.EROFS)
	}
	wrappedRemote := fmt.Errorf("remote fuse op: %w", remoteTxNotWrite)
	if got := UnixfsErrorToSyscall(wrappedRemote); got != syscall.EROFS {
		t.Errorf("remote tx not write (wrapped): got %v, want %v", got, syscall.EROFS)
	}
}
