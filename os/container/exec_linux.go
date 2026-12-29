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
// configures mount/PID/UTS/net/cgroup namespaces, and enforces strict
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
	root, err := mountS4fs(ctx, guard, effectiveRoot, spec.ReadOnlyRoot, func(fd int) (*heldMount, error) {
		return attachMountDir(fd, mountDir)
	})
	if err != nil {
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
		return res, err
	}

	// Schedule ordered teardown on every exit path: unmount the inner mounts in
	// reverse order, then the root. Each closes its /dev/s4fs channel last, so
	// kernel waiters drain cleanly.
	var inner []innerMount
	defer func() {
		// Bound the wait for the servers from here on.
		guard.arm()

		// Unmount the inner mounts in reverse order.
		for _, m := range slices.Backward(inner) {
			lost, err := m.close()
			if err != nil {
				res.Cleanup.addError("unmount " + m.target + ": " + err.Error())
			} else {
				res.Cleanup.MountsUnmounted++
			}
			res.Cleanup.addLost(m.target, lost)
		}
		lost, err := root.close()
		if err != nil {
			res.Cleanup.addError("unmount root " + mountDir + ": " + err.Error())
		} else {
			res.Cleanup.UnmountedRoot = true
		}
		res.Cleanup.addLost(root.target, lost)
		if ownedOverlay != nil {
			ownedOverlay.Release()
		}
	}()

	// Give the container a minimal /dev with a private devpts instance so
	// interactive shells can open a PTY without seeing host terminals.
	devMounts, err := mountMinimalDev(mountDir)
	for _, m := range devMounts {
		inner = append(inner, plainMount(m))
	}
	if err != nil {
		return res, err
	}

	// Attach each declared mount inside the mounted root: a tmpfs, a UnixFS
	// cursor over its own /dev/s4fs channel, or a host path as a bind mount. The
	// root and earlier mounts hold content the workload chose, so each target
	// resolves inside the root.
	for i, m := range spec.Mounts {
		if m.CopyOnWrite && m.Cursor == nil {
			scratch := filepath.Join(spec.ScratchDir, strconv.Itoa(i))
			mount, err := mountCopyOnWriteTarget(m.Source, scratch, mountDir, m.Target)
			if err != nil {
				return res, err
			}
			inner = append(inner, plainMount(mount))
			continue
		}
		if m.Tmpfs {
			mount, err := mountTmpfsTarget(mountDir, m.Target, spec.MemoryBytes, m.ReadOnly)
			if err != nil {
				return res, err
			}
			inner = append(inner, plainMount(mount))
			continue
		}
		if m.Cursor != nil {
			tree := m.Cursor
			var ownedUpper unixfs.FSCursor
			switch {
			case m.CopyOnWrite:
				var err error
				if tree, ownedUpper, err = NewWritableRootCursor(m.Cursor, nil); err != nil {
					return res, err
				}
			case m.ReadOnly:
				var err error
				if tree, err = readOnlyTree(&m, spec.Mounts[i+1:]); err != nil {
					return res, err
				}
			}
			mount, err := mountS4fs(ctx, guard, tree, m.ReadOnly, func(fd int) (*heldMount, error) {
				return attachTarget(fd, mountDir, m.Target, true)
			})
			if err != nil {
				if ownedUpper != nil {
					ownedUpper.Release()
				}
				return res, err
			}
			closeMount := mount.close
			if ownedUpper != nil {
				origClose := closeMount
				closeMount = func() (error, error) {
					lost, cerr := origClose()
					ownedUpper.Release()
					return lost, cerr
				}
			}
			inner = append(inner, innerMount{target: mount.target, close: closeMount})
			continue
		}
		if strings.TrimSpace(m.Source) == "" {
			return res, errors.New("container: mount source is required for target " + m.Target)
		}
		mount, err := bindMountTarget(m.Source, mountDir, m.Target, bindAttrs(&m))
		if err != nil {
			return res, err
		}
		inner = append(inner, plainMount(mount))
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
	cmd.Env = containerEnv(spec.Env, len(spec.EgressAllowlist) != 0)
	cmd.Stdout = &out
	cmd.Stderr = &out

	// Configure Linux namespace isolation: mount, PID, UTS, and an optional
	// cgroup namespace. Network isolation unshares CLONE_NEWNET below so the
	// container receives its own private loopback with zero host routes.
	cloneFlags := uintptr(unix.CLONE_NEWNS | unix.CLONE_NEWPID | unix.CLONE_NEWUTS)
	sysProc := &syscall.SysProcAttr{
		Cloneflags: cloneFlags,
		Chroot:     mountDir,
		// Kill the container when the locked thread that owns its mount
		// namespace exits, including when the daemon dies.
		Pdeathsig: syscall.SIGKILL,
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

	// Give an isolated container its own private network namespace on this locked
	// thread, either with an egress proxy or with only a private loopback device.
	switch {
	case len(spec.EgressAllowlist) != 0:
		allow, err := egress.ParseAllowlist(spec.EgressAllowlist)
		if err != nil {
			return res, err
		}
		stopEgress, err := startEgress(ctx, egress.NewProxy(allow, nil))
		if err != nil {
			return res, err
		}
		defer stopEgress()
	case !spec.ShareHostNetwork:
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			return res, errors.Join(errors.New("container: unshare network namespace"), err)
		}
		if err := setLoopbackUp(); err != nil {
			return res, errors.Join(errors.New("container: start loopback interface"), err)
		}
	}

	// Run the isolated container process and record its exit status and confirmed
	// process termination.
	runErr := startIsolated(cmd, spec.Privileged)
	if runErr == nil {
		runErr = cmd.Wait()
	}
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

// innerMount is one mount layered inside the container root and its teardown.
type innerMount struct {
	// target is the path the mount was attached at.
	target string
	// close detaches the mount and releases anything serving it. It returns the
	// first error of a lost write and the unmount error, if any.
	close func() (lost, err error)
}

// plainMount returns the teardown of a mount that nothing here serves.
func plainMount(m *heldMount) innerMount {
	return innerMount{target: m.target, close: func() (lost, err error) { return nil, m.unmount() }}
}

// attachMountDir attaches the detached mount fd to the host directory dir and
// owns fd.
func attachMountDir(fd int, dir string) (*heldMount, error) {
	// Open the directory, which the workload cannot reach yet.
	at, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(fd)
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	target := &rootTarget{fd: at, path: dir}
	defer target.close()
	return attachMount(fd, target)
}

// addLost records that writes to the mount at target were lost, unless err is
// nil.
func (c *ExecCleanup) addLost(target string, err error) {
	if err == nil {
		return
	}
	if c.LostWrites != "" {
		c.LostWrites += "; "
	}
	c.LostWrites += target + ": " + err.Error()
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
func bindMountTarget(source, root, target string, attrs uint64) (*heldMount, error) {
	// Clone source's mount without attaching it, and set its flags.
	tree, err := unix.OpenTree(unix.AT_FDCWD, source, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return nil, &os.PathError{Op: "clone mount", Path: source, Err: err}
	}
	var st unix.Stat_t
	if attrs != 0 {
		err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: attrs})
	}
	if err == nil {
		err = unix.Fstat(tree, &st)
	}
	if err != nil {
		_ = unix.Close(tree)
		return nil, &os.PathError{Op: "set mount flags", Path: source, Err: err}
	}

	// Attach it to a directory or a regular file like source.
	return attachTarget(tree, root, target, st.Mode&unix.S_IFMT == unix.S_IFDIR)
}

// attachTarget prepares target inside root, a directory when dir is set and a
// file otherwise, and attaches the detached mount fd to it. It owns fd.
func attachTarget(fd int, root, target string, dir bool) (*heldMount, error) {
	// Resolve the mountpoint inside the root.
	at, err := openRootTarget(root, target, dir)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	defer at.close()
	return attachMount(fd, at)
}

// mountTmpfsTarget prepares target inside root as a directory and mounts an
// empty tmpfs on it, writable by every user as /tmp is. A nonzero sizeBytes
// bounds it; otherwise the kernel's default of half the host's memory applies.
func mountTmpfsTarget(root, target string, sizeBytes uint64, readOnly bool) (*heldMount, error) {
	// Make it without device nodes or set-user-ID files.
	options := [][2]string{{"mode", "1777"}}
	if sizeBytes != 0 {
		options = append(options, [2]string{"size", strconv.FormatUint(sizeBytes, 10)})
	}
	attrs := unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV
	if readOnly {
		attrs |= unix.MOUNT_ATTR_RDONLY
	}
	fd, err := newMount("tmpfs", attrs, options...)
	if err != nil {
		return nil, err
	}
	return attachTarget(fd, root, target, true)
}

// mountCopyOnWriteTarget prepares target inside root as a directory and mounts a
// view of the host directory source on it. Changes go to scratch, which it
// creates, and source keeps its content. Others may change source meanwhile: the
// view then shows the old or the new state of a file. It needs Linux 6.7.
func mountCopyOnWriteTarget(source, scratch, root, target string) (*heldMount, error) {
	// Make the directories an overlay keeps its changes in.
	upper, work := filepath.Join(scratch, "upper"), filepath.Join(scratch, "work")
	for _, dir := range []string{scratch, upper, work} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
	}

	// Skip syncing them, since nobody reads them after the container.
	fd, err := newMount("overlay", unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV,
		[2]string{"lowerdir+", source}, [2]string{"upperdir", upper}, [2]string{"workdir", work}, [2]string{"volatile"})
	if err != nil {
		return nil, err
	}
	return attachTarget(fd, root, target, true)
}

// s4fsMount is one cursor served over a dedicated /dev/s4fs channel and
// mounted in the container.
type s4fsMount struct {
	*heldMount
	// guard may disconnect the mount, which it knows as guarded.
	guard   *stopGuard
	guarded *guardedMount
	// dev is the /dev/s4fs channel bound to the mount.
	dev *os.File
	// srv answers kernel requests from the cursor.
	srv *unixfs_s4fs.Server
	// cancel stops the serve loop.
	cancel context.CancelFunc
	// done closes when the serve loop returns.
	done chan struct{}
}

// mountS4fs opens a non-blocking /dev/s4fs channel, mounts it with attach, which
// owns the detached mount it gets, and serves cursor on it until unmount or until
// guard disconnects it. The cursor stays owned by the caller.
func mountS4fs(ctx context.Context, guard *stopGuard, cursor unixfs.FSCursor, readOnly bool, attach func(fd int) (*heldMount, error)) (*s4fsMount, error) {
	// Start the userspace server with the requested read/write mode.
	srv, err := unixfs_s4fs.NewServer(cursor, 4)
	if err != nil {
		return nil, err
	}
	srv.SetReadOnly(readOnly)
	dev, err := os.OpenFile("/dev/s4fs", os.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		srv.Close()
		return nil, err
	}

	// Mount s4fs bound to the channel's file descriptor.
	attrs := 0
	if readOnly {
		attrs = unix.MOUNT_ATTR_RDONLY
	}
	var held *heldMount
	fd, err := newMount("s4fs", attrs, [2]string{"fd", strconv.FormatUint(uint64(dev.Fd()), 10)})
	if err == nil {
		held, err = attach(fd)
	}
	if err != nil {
		_ = dev.Close()
		srv.Close()
		return nil, err
	}

	// Serve the channel until unmount cancels it.
	srvCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m := &s4fsMount{heldMount: held, guard: guard, dev: dev, srv: srv, cancel: cancel, done: make(chan struct{})}
	m.guarded = guard.add(srv, func() {
		m.disconnect()
		srv.Abort()
	})
	go func() {
		defer close(m.done)
		if err := unixfs_s4fs.ServeOpenDevice(srvCtx, dev, srv); err != nil {
			println("s4fs: serve " + held.target + ": " + err.Error())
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

// close stores what was written, detaches the mount before closing its channel,
// drains the serve loop, and releases the server. It returns the first error of a
// write that was lost and the unmount error, if any.
func (m *s4fsMount) close() (lost, err error) {
	// Store first, while every request still has an answer.
	lost = m.sync()
	err = m.unmount()
	m.disconnect()
	<-m.done

	// Collect what the server could not store.
	m.srv.Close()
	return errors.Join(m.guard.disconnected(m.guarded), lost, m.srv.LostWrites()), err
}

// minimalDevNodes lists the host character devices bound into every
// container's /dev.
var minimalDevNodes = []string{"null", "zero", "full", "random", "urandom", "tty"}

// mountMinimalDev mounts a private devpts instance at root/dev/pts, binds its
// ptmx to root/dev/ptmx, and binds the minimalDevNodes from the host. It
// returns every mount made so far, even on error, for ordered teardown.
func mountMinimalDev(root string) ([]*heldMount, error) {
	// Mount a private devpts instance.
	var mounts []*heldMount
	fd, err := newMount("devpts", unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NOEXEC, [2]string{"newinstance"}, [2]string{"ptmxmode", "0666"}, [2]string{"mode", "0620"})
	if err != nil {
		return mounts, err
	}
	pts, err := attachTarget(fd, root, "/dev/pts", true)
	if err != nil {
		return mounts, err
	}
	mounts = append(mounts, pts)

	// Bind its ptmx over /dev/ptmx.
	ptmx, err := bindMountTarget(pts.path()+"/ptmx", root, "/dev/ptmx", 0)
	if err != nil {
		return mounts, err
	}
	mounts = append(mounts, ptmx)

	// Bind the host device nodes, which must keep working as devices.
	for _, name := range minimalDevNodes {
		node, err := bindMountTarget("/dev/"+name, root, "/dev/"+name, 0)
		if err != nil {
			return mounts, err
		}
		mounts = append(mounts, node)
	}
	return mounts, nil
}
