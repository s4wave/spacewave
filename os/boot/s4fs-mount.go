//go:build linux

package boot

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"golang.org/x/sys/unix"
)

// S4FSMount manages a live Linux s4fs kernel mount and its /dev/s4fs server.
type S4FSMount struct {
	// mountPath is the directory where s4fs is mounted.
	mountPath string
	// dev is the open /dev/s4fs file bound to this mount.
	dev *os.File
	// cancel stops the /dev/s4fs userspace server goroutines.
	cancel context.CancelFunc
	// srv is the concurrent s4fs userspace request server.
	srv *unixfs_s4fs.Server
	// done closes once ServeOpenDevice has exited.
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
	// Wrap the cursor in a root FSHandle and mount it.
	if root == nil {
		return nil, errors.New("s4fs mount: root cursor is required")
	}
	handle, err := unixfs.NewFSHandle(root)
	if err != nil {
		return nil, err
	}
	return MountS4FSHandle(ctx, devPath, mountPath, handle, workers, readOnly)
}

// MountS4FSHandle mounts an existing root FSHandle at mountPath over a dedicated
// /dev/s4fs file descriptor passed via "-o fd=<N>".
func MountS4FSHandle(
	ctx context.Context,
	devPath, mountPath string,
	handle *unixfs.FSHandle,
	workers int,
	readOnly bool,
) (*S4FSMount, error) {
	// Validate inputs and construct the s4fs userspace server.
	if devPath == "" {
		devPath = "/dev/s4fs"
	}
	if mountPath == "" || handle == nil {
		return nil, errors.New("s4fs mount: mountPath and handle are required")
	}
	if err := os.MkdirAll(mountPath, 0o755); err != nil {
		return nil, err
	}
	srv, err := unixfs_s4fs.NewServerFromHandle(handle, workers)
	if err != nil {
		return nil, err
	}
	srv.SetReadOnly(readOnly)

	// Open a dedicated non-blocking /dev/s4fs channel so Go's epoll netpoller
	// serves requests without blocking OS threads and wakes instantly on Close.
	dev, err := os.OpenFile(devPath, os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		srv.Close()
		return nil, err
	}
	var flags uintptr
	if readOnly {
		flags = unix.MS_RDONLY
	}
	opts := "fd=" + strconv.FormatUint(uint64(dev.Fd()), 10)
	if err := unix.Mount("s4fs", mountPath, "s4fs", flags, opts); err != nil {
		_ = dev.Close()
		srv.Close()
		return nil, err
	}

	// Start serving kernel requests on dev until ctx cancels or Close is called.
	srvCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := unixfs_s4fs.ServeOpenDevice(srvCtx, dev, srv); err != nil {
			println("s4fs: serve " + mountPath + ": " + err.Error())
		}
	}()

	return &S4FSMount{
		mountPath: mountPath,
		dev:       dev,
		cancel:    cancel,
		srv:       srv,
		done:      done,
	}, nil
}

// Dev returns the open /dev/s4fs file descriptor for extent registration and
// kernel statistics ioctls.
func (m *S4FSMount) Dev() *os.File {
	// Return the underlying device file bound to this mount.
	return m.dev
}

// Disconnect closes the underlying /dev/s4fs channel so blocked kernel waiters
// wake immediately with EIO.
func (m *S4FSMount) Disconnect() {
	// Cancel the server context and close the device fd.
	m.cancel()
	_ = m.dev.Close()
}

// Close unmounts the s4fs mountpoint, stops the /dev/s4fs server, and releases
// all tracked child inode handles.
func (m *S4FSMount) Close() error {
	// Unmount before closing /dev/s4fs so any final flushes complete cleanly.
	var unmountErr error
	m.closeOnce.Do(func() {
		unmountErr = unix.Unmount(m.mountPath, 0)
		m.Disconnect()
		<-m.done
		m.srv.Close()
	})
	return unmountErr
}
