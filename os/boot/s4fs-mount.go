//go:build linux

package boot

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"golang.org/x/sys/unix"
)

// S4FSMount manages a live Linux s4fs kernel mount and its /dev/s4fs server.
type S4FSMount struct {
	// mountPath is the directory where s4fs is mounted.
	mountPath string
	// cancel stops the /dev/s4fs userspace server goroutines.
	cancel context.CancelFunc
	// srv is the concurrent s4fs userspace request server.
	srv *unixfs_s4fs.Server
	// done closes once ServeDevice has exited.
	done chan struct{}
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
}

// MountS4FS starts a concurrent /dev/s4fs userspace server for root and mounts
// the s4fs filesystem at mountPath.
func MountS4FS(
	ctx context.Context,
	devPath, mountPath string,
	root unixfs.FSCursor,
	workers int,
	readOnly bool,
) (*S4FSMount, error) {
	// Validate inputs and construct the s4fs userspace server.
	if devPath == "" {
		devPath = "/dev/s4fs"
	}
	if mountPath == "" || root == nil {
		return nil, errors.New("s4fs mount: mountPath and root are required")
	}
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return nil, err
	}
	srv, err := unixfs_s4fs.NewServer(root, workers)
	if err != nil {
		return nil, err
	}
	srv.SetReadOnly(readOnly)

	// Start serving /dev/s4fs before mounting so the kernel channel is ready.
	srvCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	ready := make(chan error, 1)
	go func() {
		defer close(done)
		err := unixfs_s4fs.ServeDevice(srvCtx, devPath, srv)
		select {
		case ready <- err:
		default:
		}
	}()

	// Mount s4fs with read/write (default) or read-only flags.
	var flags uintptr
	if readOnly {
		flags = unix.MS_RDONLY
	}
	if err := unix.Mount("s4fs", mountPath, "s4fs", flags, ""); err != nil {
		cancel()
		<-done
		srv.Close()
		return nil, err
	}
	return &S4FSMount{
		mountPath: mountPath,
		cancel:    cancel,
		srv:       srv,
		done:      done,
	}, nil
}

// Close unmounts the s4fs mountpoint, stops the /dev/s4fs server, and releases
// all tracked inode handles.
func (m *S4FSMount) Close() error {
	// Unmount before closing /dev/s4fs so any final flushes complete cleanly.
	var unmountErr error
	m.closeOnce.Do(func() {
		unmountErr = unix.Unmount(m.mountPath, 0)
		m.cancel()
		<-m.done
		m.srv.Close()
	})
	return unmountErr
}
