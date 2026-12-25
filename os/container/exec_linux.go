//go:build linux

package os_container

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	"github.com/s4wave/spacewave/os/container/egress"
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
//
// Every mount lives in a private mount namespace owned by one locked OS
// thread, and the container dies with that thread (Pdeathsig), so when the
// process exits without running the deferred teardown the kernel releases
// the whole mount tree. The host mount table never sees the mounts.
func RunInNamespaceWithOptions(
	ctx context.Context,
	spec *ContainerSpec,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
	mountDir string,
) (*ExecResult, error) {
	// Run the whole container lifetime on one dedicated locked thread.
	type runResult struct {
		res *ExecResult
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		// The thread is never unlocked: it exits with this goroutine and
		// takes the private mount namespace with it.
		runtime.LockOSThread()
		if err := enterPrivateMountNamespace(); err != nil {
			done <- runResult{res: &ExecResult{ExitCode: -1}, err: err}
			return
		}
		res, err := runInPrivateNamespace(ctx, spec, rootCursor, upperCursor, mountDir)
		done <- runResult{res: res, err: err}
	}()
	out := <-done
	return out.res, out.err
}

// enterPrivateMountNamespace moves the calling locked thread into a new mount
// namespace whose mounts do not propagate back to the host.
func enterPrivateMountNamespace() error {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return errors.Join(errors.New("container: unshare mount namespace"), err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return errors.Join(errors.New("container: make mounts private"), err)
	}
	return nil
}

// runInPrivateNamespace mounts the container tree and runs the entrypoint. It
// must run on the locked thread that entered the private mount namespace.
func runInPrivateNamespace(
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

	// Create the container's cgroup with its limits, and delete it after the
	// mounts are gone.
	var cg *containerCgroup
	if spec.MilliCPU != 0 || spec.MemoryBytes != 0 {
		var err error
		cg, err = newContainerCgroup(spec.CgroupPath, spec.Name, spec.MilliCPU, spec.MemoryBytes)
		if err != nil {
			return res, err
		}
		defer func() {
			if err := cg.remove(); err != nil {
				res.Cleanup.RemoveCgroup = cg.remove
			}
		}()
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

	// Mount the root over its own /dev/s4fs channel. A server that stops
	// answering must not keep a stopped container alive.
	guard := &stopGuard{limit: stopStall}
	defer guard.release()
	defer context.AfterFunc(ctx, guard.arm)()
	root, err := mountS4fs(ctx, guard, effectiveRoot, mountDir, spec.ReadOnlyRoot)
	if err != nil {
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		return res, err
	}

	// Schedule ordered teardown on every exit path: unmount the inner mounts in
	// reverse order, then the root, and only then close each /dev/s4fs channel
	// so kernel waiters drain cleanly.
	var inner []innerMount
	defer func() {
		// Bound the wait for the servers from here on.
		guard.arm()

		// Unmount the inner mounts in reverse order.
		for _, m := range slices.Backward(inner) {
			if err := m.unmount(); err != nil {
				res.Cleanup.addError("unmount " + m.target + ": " + err.Error())
			} else {
				res.Cleanup.MountsUnmounted++
			}
		}
		if err := root.unmount(); err != nil {
			res.Cleanup.addError("unmount root " + mountDir + ": " + err.Error())
		} else {
			res.Cleanup.UnmountedRoot = true
		}
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
	}()

	// Give the container a minimal /dev with a private devpts instance so
	// interactive shells can open a PTY without seeing host terminals.
	devMounts, err := mountMinimalDev(mountDir)
	inner = append(inner, devMounts...)
	if err != nil {
		return res, err
	}

	// Attach each declared mount inside the mounted root: a tmpfs, a UnixFS
	// cursor over its own /dev/s4fs channel, or a host path as a bind mount. The
	// root and earlier mounts hold content the workload chose, so each target
	// resolves inside the root.
	for _, m := range spec.Mounts {
		if m.Tmpfs {
			mount, err := mountTmpfsTarget(mountDir, m.Target, spec.MemoryBytes, m.ReadOnly)
			if err != nil {
				return res, err
			}
			inner = append(inner, mount)
			continue
		}
		if m.Cursor != nil {
			mount, err := mountCursorTarget(ctx, guard, m.Cursor, mountDir, m.Target, m.ReadOnly)
			if err != nil {
				return res, err
			}
			inner = append(inner, mount)
			continue
		}
		if strings.TrimSpace(m.Source) == "" {
			return res, errors.New("container: mount source is required for target " + m.Target)
		}
		mount, err := bindMountTarget(m.Source, mountDir, m.Target, bindAttrs(&m))
		if err != nil {
			return res, err
		}
		inner = append(inner, mount)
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
	cmd.Env = []string{}
	if len(spec.EgressAllowlist) != 0 {
		cmd.Env = append(cmd.Env, egressEnv...)
	}
	cmd.Env = append(cmd.Env, spec.Env...)
	cmd.Stdout = &out
	cmd.Stderr = &out

	// Configure Linux namespace isolation: mount, PID, UTS, and by default
	// network isolation (NET_NONE), plus optional user and cgroup namespaces.
	cloneFlags := uintptr(unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUTS)
	if !spec.ShareHostNetwork && len(spec.EgressAllowlist) == 0 {
		cloneFlags |= unix.CLONE_NEWNET
	}
	sysProc := &syscall.SysProcAttr{
		Cloneflags: cloneFlags,
		Chroot:     mountDir,
		// Kill the container when the locked thread that owns its mount
		// namespace exits, including when the daemon dies.
		Pdeathsig: syscall.SIGKILL,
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
	switch {
	case cg != nil:
		cgFile = cg.dir
	case spec.CgroupPath != "":
		cgFile, err = os.Open(spec.CgroupPath)
		if err != nil {
			return res, err
		}
		defer func() { _ = cgFile.Close() }()
	}
	if cgFile != nil {
		sysProc.Cloneflags |= unix.CLONE_NEWCGROUP
		sysProc.UseCgroupFD = true
		sysProc.CgroupFD = int(cgFile.Fd())
	}
	cmd.SysProcAttr = sysProc

	// Give a container with an egress allowlist a network that holds only its
	// proxy. The process inherits it from this thread.
	if len(spec.EgressAllowlist) != 0 {
		allow, err := egress.ParseAllowlist(spec.EgressAllowlist)
		if err != nil {
			return res, err
		}
		stopEgress, err := startEgress(ctx, egress.NewProxy(allow, nil))
		if err != nil {
			return res, err
		}
		defer stopEgress()
	}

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

// addError records one teardown error.
func (c *ExecCleanup) addError(msg string) {
	if c.Error != "" {
		c.Error += "; "
	}
	c.Error += msg
}

// bindAttrs returns the MOUNT_ATTR flags m asks for.
func bindAttrs(m *MountSpec) uint64 {
	// Translate each option of a bind mount.
	var attrs uint64
	if m.ReadOnly {
		attrs |= unix.MOUNT_ATTR_RDONLY
	}
	if m.NoSuidNoDev {
		attrs |= unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV
	}
	return attrs
}

// bindMountTarget prepares target inside root as a file or directory matching
// source and bind-mounts source onto it. The mount has the flags of source's own
// mount and attrs, a set of MOUNT_ATTR flags.
//
// The mount gets its flags while it is detached and is then attached to the
// opened mountpoint. No step after the lookup names a path, so a workload that
// swaps directories meanwhile can neither redirect the flags to another mount
// nor use this one without them. It needs Linux 5.12.
func bindMountTarget(source, root, target string, attrs uint64) (innerMount, error) {
	// Clone source's mount without attaching it, and set its flags.
	tree, err := unix.OpenTree(unix.AT_FDCWD, source, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return innerMount{}, &os.PathError{Op: "clone mount", Path: source, Err: err}
	}
	defer func() { _ = unix.Close(tree) }()
	if attrs != 0 {
		if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: attrs}); err != nil {
			return innerMount{}, &os.PathError{Op: "set mount flags", Path: source, Err: err}
		}
	}

	// Resolve the mountpoint, a directory or a regular file like source.
	var st unix.Stat_t
	if err := unix.Fstat(tree, &st); err != nil {
		return innerMount{}, &os.PathError{Op: "stat", Path: source, Err: err}
	}
	at, err := openRootTarget(root, target, st.Mode&unix.S_IFMT == unix.S_IFDIR)
	if err != nil {
		return innerMount{}, err
	}
	defer at.close()

	// Attach the finished mount to the opened mountpoint.
	if err := unix.MoveMount(tree, "", at.fd, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return innerMount{}, &os.PathError{Op: "attach mount", Path: target, Err: err}
	}
	return innerMount{target: at.path, unmount: unmountFunc(at.path)}, nil
}

// mountCursorTarget prepares target inside root as a directory and mounts cursor
// on it over a dedicated /dev/s4fs channel, which guard watches.
func mountCursorTarget(ctx context.Context, guard *stopGuard, cursor unixfs.FSCursor, root, target string, readOnly bool) (innerMount, error) {
	// Resolve the mountpoint inside the root.
	at, err := openRootTarget(root, target, true)
	if err != nil {
		return innerMount{}, err
	}
	defer at.close()

	// Mount on the resolved inode and unmount by its resolved path.
	sm, err := mountS4fs(ctx, guard, cursor, at.fdPath(), readOnly)
	if err != nil {
		return innerMount{}, err
	}
	sm.target = at.path
	return innerMount{target: at.path, unmount: sm.unmount}, nil
}

// mountTmpfsTarget prepares target inside root as a directory and mounts an
// empty tmpfs on it, writable by every user as /tmp is. A nonzero sizeBytes
// bounds it; otherwise the kernel's default of half the host's memory applies.
func mountTmpfsTarget(root, target string, sizeBytes uint64, readOnly bool) (innerMount, error) {
	// Resolve the mountpoint inside the root.
	at, err := openRootTarget(root, target, true)
	if err != nil {
		return innerMount{}, err
	}
	defer at.close()

	// Mount it without device nodes or set-user-ID files.
	opts := "mode=1777"
	if sizeBytes != 0 {
		opts += ",size=" + strconv.FormatUint(sizeBytes, 10)
	}
	flags := uintptr(unix.MS_NOSUID | unix.MS_NODEV)
	if readOnly {
		flags |= unix.MS_RDONLY
	}
	if err := unix.Mount("tmpfs", at.fdPath(), "tmpfs", flags, opts); err != nil {
		return innerMount{}, &os.PathError{Op: "mount tmpfs", Path: target, Err: err}
	}
	return innerMount{target: at.path, unmount: unmountFunc(at.path)}, nil
}

// innerMount is one mount layered inside the container root and its teardown.
type innerMount struct {
	// target is the host-side path of the mountpoint.
	target string
	// unmount detaches the mount and releases anything serving it.
	unmount func() error
}

// unmountFunc returns a teardown func that detaches target.
func unmountFunc(target string) func() error {
	return func() error { return unix.Unmount(target, unix.UMOUNT_NOFOLLOW) }
}

// s4fsMount is one cursor served over a dedicated /dev/s4fs channel and
// mounted at target.
type s4fsMount struct {
	// target is the mountpoint path.
	target string
	// dev is the /dev/s4fs channel bound to the mount.
	dev *os.File
	// srv answers kernel requests from cursor.
	srv *unixfs_s4fs.Server
	// cancel stops the serve loop.
	cancel context.CancelFunc
	// done closes when the serve loop returns.
	done chan struct{}
}

// mountS4fs opens a non-blocking /dev/s4fs channel, mounts it at target, and
// serves cursor on it until unmount or until guard disconnects it. The cursor
// stays owned by the caller.
func mountS4fs(ctx context.Context, guard *stopGuard, cursor unixfs.FSCursor, target string, readOnly bool) (*s4fsMount, error) {
	// Start the userspace server with the requested read/write mode.
	srv, err := unixfs_s4fs.NewServer(cursor, 4)
	if err != nil {
		return nil, err
	}
	srv.SetReadOnly(readOnly)
	srv.OnFinished(guard.progress)
	dev, err := os.OpenFile("/dev/s4fs", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		srv.Close()
		return nil, err
	}

	// Mount s4fs bound to the channel's file descriptor.
	opts := "fd=" + strconv.FormatUint(uint64(dev.Fd()), 10)
	var flags uintptr
	if readOnly {
		flags = unix.MS_RDONLY
	}
	if err := unix.Mount("s4fs", target, "s4fs", flags, opts); err != nil {
		_ = dev.Close()
		srv.Close()
		return nil, err
	}

	// Serve the channel until unmount cancels it.
	srvCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m := &s4fsMount{target: target, dev: dev, srv: srv, cancel: cancel, done: make(chan struct{})}
	guard.add(m.disconnect)
	go func() {
		defer close(m.done)
		if err := unixfs_s4fs.ServeOpenDevice(srvCtx, dev, srv); err != nil {
			println("s4fs: serve " + target + ": " + err.Error())
		}
	}()
	return m, nil
}

// disconnect stops serving the mount. Requests that still wait, and any later
// one, fail.
func (m *s4fsMount) disconnect() {
	m.cancel()
	_ = m.dev.Close()
}

// unmount detaches the mount before closing its channel, drains the serve
// loop, and releases the server. It returns the unmount error, if any.
func (m *s4fsMount) unmount() error {
	// Detach first so no new kernel requests arrive, then stop serving.
	err := unix.Unmount(m.target, unix.UMOUNT_NOFOLLOW)
	m.disconnect()
	<-m.done
	m.srv.Close()
	return err
}

// minimalDevNodes lists the host character devices bound into every
// container's /dev.
var minimalDevNodes = []string{"null", "zero", "full", "random", "urandom", "tty"}

// mountMinimalDev mounts a private devpts instance at root/dev/pts, binds its
// ptmx to root/dev/ptmx, and binds the minimalDevNodes from the host. It
// returns every mount made so far, even on error, for ordered teardown.
func mountMinimalDev(root string) ([]innerMount, error) {
	// Mount a private devpts instance.
	var mounts []innerMount
	pts, err := openRootTarget(root, "/dev/pts", true)
	if err != nil {
		return mounts, err
	}
	defer pts.close()
	if err := unix.Mount("devpts", pts.fdPath(), "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666,mode=0620"); err != nil {
		return mounts, errors.Join(errors.New("mount devpts"), err)
	}
	mounts = append(mounts, innerMount{target: pts.path, unmount: unmountFunc(pts.path)})

	// Bind its ptmx over /dev/ptmx.
	ptmx, err := bindMountTarget(filepath.Join(pts.path, "ptmx"), root, "/dev/ptmx", 0)
	if err != nil {
		return mounts, err
	}
	mounts = append(mounts, ptmx)

	// Bind the host device nodes, which must keep working as devices.
	for _, name := range minimalDevNodes {
		node, err := bindMountTarget(filepath.Join("/dev", name), root, "/dev/"+name, 0)
		if err != nil {
			return mounts, err
		}
		mounts = append(mounts, node)
	}
	return mounts, nil
}
