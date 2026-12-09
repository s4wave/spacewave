//go:build linux

package os_container

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"golang.org/x/sys/unix"
)

// RunInNamespace mounts rootCursor over s4fs at mountDir and executes
// spec.Entrypoint inside isolated Linux namespaces with no Docker daemon.
func RunInNamespace(
	ctx context.Context,
	spec *ContainerSpec,
	rootCursor unixfs.FSCursor,
	mountDir string,
) (string, error) {
	res, err := RunInNamespaceWithOptions(ctx, spec, rootCursor, nil, mountDir)
	if res == nil {
		return "", err
	}
	return res.Output, err
}

// RunInNamespaceWithOptions mounts rootCursor (wrapped in a writable CoW
// OverlayFSCursor over upperCursor unless spec.ReadOnlyRoot is true) over
// /dev/s4fs at mountDir, applies spec.Mounts, spec.Env, and spec.WorkDir,
// configures mount/PID/UTS/net/user/cgroup namespaces, and enforces strict
// unmount-before-close cleanup.
func RunInNamespaceWithOptions(
	ctx context.Context,
	spec *ContainerSpec,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
	mountDir string,
) (*ExecResult, error) {
	// Validate inputs and prepare the mountpoint directory.
	res := &ExecResult{ExitCode: -1}
	if err := spec.Validate(); err != nil {
		return res, err
	}
	if rootCursor == nil || mountDir == "" {
		return res, errors.New("container: root cursor and mountDir are required")
	}
	if len(spec.Entrypoint) == 0 {
		return res, errors.New("container: entrypoint is required")
	}
	if err := os.MkdirAll(mountDir, 0o755); err != nil {
		return res, err
	}

	// Attach a writable CoW OverlayFSCursor unless the spec requests a read-only
	// root, avoiding any host temporary-directory copy of the base tree.
	effectiveRoot := rootCursor
	var ownedOverlay unixfs.FSCursor
	if !spec.ReadOnlyRoot {
		overlayRoot, _, err := NewWritableRootCursor(rootCursor, upperCursor)
		if err != nil {
			return res, err
		}
		effectiveRoot = overlayRoot
		ownedOverlay = overlayRoot
	}

	// Open a dedicated non-blocking /dev/s4fs channel and start the userspace
	// s4fs server with the requested read/write mode.
	srv, err := unixfs_s4fs.NewServer(effectiveRoot, 4)
	if err != nil {
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		return res, err
	}
	srv.SetReadOnly(spec.ReadOnlyRoot)
	dev, err := os.OpenFile("/dev/s4fs", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		srv.Close()
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		return res, err
	}

	// Mount s4fs bound to dev's file descriptor.
	opts := "fd=" + strconv.FormatUint(uint64(dev.Fd()), 10)
	var mountFlags uintptr
	if spec.ReadOnlyRoot {
		mountFlags = unix.MS_RDONLY
	}
	if err := unix.Mount("s4fs", mountDir, "s4fs", mountFlags, opts); err != nil {
		_ = dev.Close()
		srv.Close()
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		return res, err
	}

	// Serve /dev/s4fs concurrently and schedule ordered unmount-before-close
	// cleanup on every exit path.
	srvCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = unixfs_s4fs.ServeOpenDevice(srvCtx, dev, srv)
	}()
	var mountedTargets []string
	defer func() {
		// Unmount bind mounts in reverse order, then unmount the root s4fs
		// mountpoint before closing /dev/s4fs so kernel waiters drain cleanly.
		var cleanupErrs []string
		for _, target := range slices.Backward(mountedTargets) {
			if err := unix.Unmount(target, 0); err != nil {
				cleanupErrs = append(cleanupErrs, "unmount "+target+": "+err.Error())
			} else {
				res.Cleanup.MountsUnmounted++
			}
		}
		if err := unix.Unmount(mountDir, 0); err != nil {
			cleanupErrs = append(cleanupErrs, "unmount root "+mountDir+": "+err.Error())
		} else {
			res.Cleanup.UnmountedRoot = true
		}

		// Close /dev/s4fs after unmounting, drain the server loop, and release
		// any owned overlay cursor.
		cancel()
		_ = dev.Close()
		<-done
		srv.Close()
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		if len(cleanupErrs) != 0 {
			res.Cleanup.Error = strings.Join(cleanupErrs, "; ")
		}
	}()

	// Bind-mount any declared host mounts inside the mounted root.
	for _, m := range spec.Mounts {
		if strings.TrimSpace(m.Source) == "" {
			continue
		}
		target := filepath.Join(mountDir, filepath.Clean(m.Target))
		if err := bindMountTarget(m.Source, target, m.ReadOnly); err != nil {
			return res, err
		}
		mountedTargets = append(mountedTargets, target)
	}

	// Build the container command with explicit working directory.
	argv := append(append([]string(nil), spec.Entrypoint[1:]...), spec.Args...)
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, spec.Entrypoint[0], argv...) //nolint:gosec // operator-specified container entrypoint
	workDir := spec.WorkDir
	if workDir == "" {
		workDir = "/"
	}
	cmd.Dir = workDir

	// Configure explicit environment and combined output capture.
	cmd.Env = slices.Clone(spec.Env)
	if cmd.Env == nil {
		cmd.Env = []string{}
	}
	cmd.Stdout = &out
	cmd.Stderr = &out

	// Configure Linux namespace isolation: mount, PID, UTS, and by default
	// network isolation (NET_NONE), plus optional user and cgroup namespaces.
	cloneFlags := uintptr(unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUTS)
	if !spec.ShareHostNetwork {
		cloneFlags |= unix.CLONE_NEWNET
	}
	sysProc := &syscall.SysProcAttr{
		Cloneflags: cloneFlags,
		Chroot:     mountDir,
	}
	if spec.UnshareUser {
		sysProc.Cloneflags |= unix.CLONE_NEWUSER
		sysProc.UidMappings = []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getuid(), Size: 1},
		}
		sysProc.GidMappings = []syscall.SysProcIDMap{
			{ContainerID: 0, HostID: os.Getgid(), Size: 1},
		}
	}
	var cgFile *os.File
	if spec.CgroupPath != "" {
		cgFile, err = os.Open(spec.CgroupPath)
		if err != nil {
			return res, err
		}
		defer func() { _ = cgFile.Close() }()
		sysProc.Cloneflags |= unix.CLONE_NEWCGROUP
		sysProc.UseCgroupFD = true
		sysProc.CgroupFD = int(cgFile.Fd())
	}
	cmd.SysProcAttr = sysProc

	// Run the isolated container process and record its exit status and confirmed
	// process termination.
	runErr := cmd.Run()
	res.Output = out.String()
	res.Cleanup.RuntimeStopped = true
	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			res.ExitCode = exitErr.ExitCode()
		}
		return res, runErr
	}
	res.ExitCode = 0
	return res, nil
}

// bindMountTarget prepares target as a file or directory matching source and
// bind-mounts source onto target, applying read-only remount when requested.
func bindMountTarget(source, target string, readOnly bool) error {
	// Stat source to determine whether the target mountpoint is a directory or
	// regular file/socket.
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_RDONLY, 0o644)
		if err != nil {
			return err
		}
		_ = f.Close()
	}

	// Bind-mount source onto target and optionally remount read-only.
	if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if readOnly {
		if err := unix.Mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
			_ = unix.Unmount(target, 0)
			return err
		}
	}
	return nil
}
