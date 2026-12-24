//go:build linux

package guest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"sync"

	"bazil.org/fuse"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_fuse "github.com/s4wave/spacewave/db/unixfs/fuse"
	os_mounthelper "github.com/s4wave/spacewave/os/mounthelper"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// fuseMounter mounts UnixFS trees through the guest kernel's FUSE filesystem,
// which both Spacewave OS and stock Linux kernels have.
type fuseMounter struct {
	// helper makes fusermount3 available once, before the first mount.
	helper func() error
}

// newMounter returns the FUSE mounter.
func newMounter() Mounter {
	return &fuseMounter{helper: sync.OnceValue(os_mounthelper.EnsurePath)}
}

// MountUnixFS mounts root at target with FUSE.
func (m *fuseMounter) MountUnixFS(ctx context.Context, target string, root *unixfs.FSHandle, readOnly bool) (Mounted, error) {
	// Prepare the mountpoint and the mount helper.
	if err := m.helper(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return nil, err
	}

	// Let every guest user read the tree, which only root may grant. The host can
	// change a read-only tree, so ask the kernel to refuse writes without telling
	// the server that the tree is immutable, which would cache it for a day.
	var opts []fuse.MountOption
	if os.Geteuid() == 0 {
		opts = append(opts, fuse.AllowOther())
	}
	if readOnly {
		opts = append(opts, fuse.ReadOnly())
	}
	le := logrus.NewEntry(logrus.New()).WithField("mount", target)
	fs, err := unixfs_fuse.Mount(context.WithoutCancel(ctx), le, target, root, false, false, opts)
	if err != nil {
		return nil, err
	}

	// Answer the kernel until the mount is detached or its channel closes.
	mounted := &fuseMounted{target: target, fs: fs, done: make(chan struct{})}
	go func() {
		defer close(mounted.done)
		_ = fs.Serve()
	}()
	return mounted, nil
}

// MountTmpfs mounts a tmpfs at target.
func (m *fuseMounter) MountTmpfs(target string, readOnly bool) error {
	// Prepare the mountpoint and map the access mode to mount flags.
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	var flags uintptr = unix.MS_NOSUID | unix.MS_NODEV
	if readOnly {
		flags |= unix.MS_RDONLY
	}

	// Keep a tmpfs that is already there, so a restored guest keeps its files.
	var st unix.Statfs_t
	if err := unix.Statfs(target, &st); err == nil && st.Type == unix.TMPFS_MAGIC && isMountpoint(target) {
		return nil
	}
	return unix.Mount("tmpfs", target, "tmpfs", flags, "mode=1777")
}

// isMountpoint reports whether target is the root of a mount.
func isMountpoint(target string) bool {
	var self, parent unix.Stat_t
	if unix.Lstat(target, &self) != nil || unix.Lstat(target+"/..", &parent) != nil {
		return false
	}
	return self.Dev != parent.Dev
}

// fuseMounted is one live FUSE mount.
type fuseMounted struct {
	// target is the mountpoint.
	target string
	// fs owns the kernel channel.
	fs *unixfs_fuse.RootFS
	// done closes when the server stops.
	done chan struct{}
}

// Done closes when the server stops answering the kernel.
func (m *fuseMounted) Done() <-chan struct{} {
	return m.done
}

// Unmount detaches the mount from the tree at once. Closing the channel then
// fails every request a guest process still has open, so none of them hangs.
func (m *fuseMounted) Unmount() error {
	// Detach even a busy mount. Without root only the setuid helper may do that.
	err := unix.Unmount(m.target, unix.MNT_DETACH)
	if err == unix.EPERM {
		var out []byte
		out, err = exec.Command(os_mounthelper.Name, "-u", "-z", "--", m.target).CombinedOutput() //nolint:gosec // The target was checked and follows "--".
		if err != nil {
			err = errors.Wrapf(err, "unmount %s: %s", m.target, bytes.TrimSpace(out))
		}
	}

	// Close the channel and wait for the server to stop.
	m.fs.Close()
	<-m.done
	return err
}

// _ is a type assertion
var _ Mounter = (*fuseMounter)(nil)
