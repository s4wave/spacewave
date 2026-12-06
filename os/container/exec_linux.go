//go:build linux

package os_container

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"golang.org/x/sys/unix"
)

// RunInNamespace mounts rootCursor over s4fs at mountDir and executes
// spec.Command inside isolated Linux mount, PID, and UTS namespaces with no
// Docker daemon.
func RunInNamespace(
	ctx context.Context,
	spec *ContainerSpec,
	rootCursor unixfs.FSCursor,
	mountDir string,
) (string, error) {
	// Validate the spec and create the mountpoint directory.
	if err := spec.Validate(); err != nil {
		return "", err
	}
	if rootCursor == nil || mountDir == "" {
		return "", errors.New("container: root cursor and mountDir are required")
	}
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		return "", err
	}

	// Open a dedicated non-blocking /dev/s4fs channel and mount rootCursor.
	srv, err := unixfs_s4fs.NewServer(rootCursor, 4)
	if err != nil {
		return "", err
	}
	srv.SetReadOnly(true)
	dev, err := os.OpenFile("/dev/s4fs", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		srv.Close()
		return "", err
	}

	// Mount s4fs read-only bound to dev's file descriptor.
	opts := "fd=" + strconv.FormatUint(uint64(dev.Fd()), 10)
	if err := unix.Mount("s4fs", mountDir, "s4fs", unix.MS_RDONLY, opts); err != nil {
		_ = dev.Close()
		srv.Close()
		return "", err
	}

	// Serve /dev/s4fs concurrently and schedule ordered cleanup on exit.
	srvCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = unixfs_s4fs.ServeOpenDevice(srvCtx, dev, srv)
	}()
	defer func() {
		// Unmount before closing /dev/s4fs so kernel waiters drain cleanly.
		_ = unix.Unmount(mountDir, 0)
		cancel()
		_ = dev.Close()
		<-done
		srv.Close()
	}()

	// Build the container command and configure Linux namespace isolation.
	if len(spec.Entrypoint) == 0 {
		return "", errors.New("container: entrypoint is required")
	}
	argv := append(append([]string(nil), spec.Entrypoint[1:]...), spec.Args...)
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, spec.Entrypoint[0], argv...) //nolint:gosec // operator-specified container entrypoint
	cmd.Dir = "/"
	cmd.Stdout = &out
	cmd.Stderr = &out

	// Run inside isolated mount, PID, and UTS namespaces chrooted to mountDir.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUTS,
		Chroot:     mountDir,
	}
	if err := cmd.Run(); err != nil {
		return out.String(), err
	}
	return out.String(), nil
}
