//go:build linux

package os_container

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// TestRootTargetStaysInRoot checks that links in a container's content cannot
// move a mountpoint to a host path.
func TestRootTargetStaysInRoot(t *testing.T) {
	// Build a root whose content links to a host directory beside it.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, host := filepath.Join(base, "root"), filepath.Join(base, "host")
	for _, dir := range []string{filepath.Join(root, "real"), host} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, dest := range map[string]string{
		"absolute": host,
		"relative": "../host",
		"inside":   "/real",
	} {
		if err := os.Symlink(dest, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}

	// Resolve each target to its path in the root, or a refusal.
	for _, test := range []struct {
		// target is the requested mountpoint.
		target string
		// want is its path in the root, or empty when it must be refused.
		want string
		// dir asks for a directory rather than a file.
		dir bool
	}{
		{target: "/new/deep/dir", want: "new/deep/dir", dir: true},
		{target: "/new/file", want: "new/file"},
		{target: "/inside/cache", want: "real/cache", dir: true},
		{target: "/../../escape", want: "escape", dir: true},
		{target: "/absolute", dir: true},
		{target: "/absolute/cache", dir: true},
		{target: "/relative/cache", dir: true},
		{target: "/absolute/file"},
		{target: "/", dir: true},
	} {
		at, err := openRootTarget(root, test.target, test.dir)
		if test.want == "" {
			if err == nil {
				t.Errorf("%s resolved to %s, want a refusal", test.target, at.path)
				at.close()
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", test.target, err)
			continue
		}
		got, err := os.Readlink((&heldMount{fd: at.fd}).path())
		at.close()
		if want := filepath.Join(root, test.want); err != nil || got != want {
			t.Errorf("%s resolved to %s, %v, want %s", test.target, got, err, want)
		}
	}

	// Nothing was created on the host side.
	entries, err := os.ReadDir(host)
	if err != nil || len(entries) != 0 {
		t.Fatalf("host directory has %v, %v", entries, err)
	}
}

// TestBindMountTargetSharesSource binds a directory at a linked target and
// checks that both sides share content, that requested flags hold, and that the
// source's own flags stay. It needs the right to mount, which "unshare -Urm"
// grants.
func TestBindMountTargetSharesSource(t *testing.T) {
	// Enter a private mount namespace on a thread that ends with the test.
	runtime.LockOSThread()
	if err := enterPrivateMountNamespace(); err != nil {
		runtime.UnlockOSThread()
		t.Skipf("needs CAP_SYS_ADMIN: %v", err)
	}

	// Link the target's parent inside the root and to a host path name.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", base, "tmpfs", unix.MS_NOEXEC|unix.MS_NOATIME, ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Unmount(base, 0) }()
	root, source := filepath.Join(base, "root"), filepath.Join(base, "cache")
	for _, dir := range []string{filepath.Join(root, "real"), source} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/real", filepath.Join(root, "work")); err != nil {
		t.Fatal(err)
	}

	// Mount it as it is, as a cache, and as a read-only cache.
	for _, spec := range []MountSpec{{}, {NoSuidNoDev: true}, {NoSuidNoDev: true, ReadOnly: true}} {
		mount, err := bindMountTarget(source, root, "/work/cache", bindAttrs(&spec))
		if err != nil {
			t.Fatal(err)
		}
		err = os.WriteFile(filepath.Join(root, "real/cache/entry"), []byte("x"), 0o600)
		if (err != nil) != spec.ReadOnly {
			t.Errorf("write with %+v = %v", spec, err)
		}
		if _, err := os.Stat(filepath.Join(source, "entry")); err != nil {
			t.Errorf("source does not share the mount: %v", err)
		}

		// Compare all flags, so a lost or added one fails.
		want := int64(unix.ST_NOEXEC | unix.ST_NOATIME)
		if spec.NoSuidNoDev {
			want |= unix.ST_NOSUID | unix.ST_NODEV
		}
		if spec.ReadOnly {
			want |= unix.ST_RDONLY
		}
		const all = unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC | unix.ST_NOATIME | unix.ST_NODIRATIME | unix.ST_RELATIME
		var st unix.Statfs_t
		if err := unix.Statfs(mount.path(), &st); err != nil || st.Flags&all != want {
			t.Errorf("mount flags with %+v = %#x, %v, want %#x", spec, st.Flags, err, want)
		}
		if err := mount.unmount(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTmpfsTargetStaysInRoot mounts a tmpfs at a linked target and checks its flags,
// that it starts empty, and that a link to a host directory is refused. It needs
// the right to mount, as above.
func TestTmpfsTargetStaysInRoot(t *testing.T) {
	// Enter a private mount namespace on a thread that ends with the test.
	runtime.LockOSThread()
	if err := enterPrivateMountNamespace(); err != nil {
		runtime.UnlockOSThread()
		t.Skipf("needs CAP_SYS_ADMIN: %v", err)
	}

	// Link one target inside the root and one to a host directory.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, host := filepath.Join(base, "root"), filepath.Join(base, "host")
	for _, dir := range []string{filepath.Join(root, "real/scratch"), host} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, dest := range map[string]string{"work": "/real", "escape": host} {
		if err := os.Symlink(dest, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "real/scratch/image"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Mount it writable and read-only over a directory with content.
	for _, readOnly := range []bool{false, true} {
		mount, err := mountTmpfsTarget(root, "/work/scratch", 0, readOnly)
		if err != nil {
			t.Fatal(err)
		}
		at, err := os.Readlink(mount.path())
		if want := filepath.Join(root, "real/scratch"); err != nil || at != want {
			t.Errorf("mounted at %s, %v, want %s", at, err, want)
		}
		if entries, err := os.ReadDir(at); err != nil || len(entries) != 0 {
			t.Errorf("tmpfs holds %v, %v, want nothing", entries, err)
		}
		if err := os.WriteFile(filepath.Join(at, "entry"), nil, 0o600); (err != nil) != readOnly {
			t.Errorf("write with readOnly=%v = %v", readOnly, err)
		}
		var st unix.Statfs_t
		const want = unix.ST_NOSUID | unix.ST_NODEV
		if err := unix.Statfs(at, &st); err != nil || st.Type != unix.TMPFS_MAGIC || st.Flags&want != want {
			t.Errorf("mount type %#x flags %#x, %v, want a tmpfs with %#x", st.Type, st.Flags, err, want)
		}
		if err := mount.unmount(); err != nil {
			t.Fatal(err)
		}
	}

	// Refuse a target that leaves the root.
	if mount, err := mountTmpfsTarget(root, "/escape/scratch", 0, false); err == nil {
		_ = mount.unmount()
		t.Errorf("mounted a tmpfs at %s, outside the root", mount.target)
	}
	if entries, err := os.ReadDir(host); err != nil || len(entries) != 0 {
		t.Errorf("host directory has %v, %v", entries, err)
	}
}

// TestBindMountTargetIgnoresSwappedPath mounts read-only while the mountpoint's
// parent and a link to a host directory keep trading places. The flags must
// never land on the host mount behind the link. It needs the right to mount, as
// above.
func TestBindMountTargetIgnoresSwappedPath(t *testing.T) {
	// Mount on a thread that ends with its private mount namespace, so the
	// directories hold no mount when the test removes them.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		result <- mountWhileSwapping(base)
	}()
	if err := <-result; errors.Is(err, unix.EPERM) {
		t.Skipf("needs CAP_SYS_ADMIN: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
}

// mountWhileSwapping makes read-only mounts under base while another thread
// swaps their path, and fails when a flag reaches the host mount. It leaves the
// calling thread in a private mount namespace.
func mountWhileSwapping(base string) error {
	// Mount something at the host path that the swapped target would name.
	if err := enterPrivateMountNamespace(); err != nil {
		return err
	}
	root, source, host := filepath.Join(base, "root"), filepath.Join(base, "source"), filepath.Join(base, "host")
	victim := filepath.Join(host, "dir")
	for _, dir := range []string{filepath.Join(root, "work/dir"), source, victim} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := unix.Mount("tmpfs", victim, "tmpfs", 0, ""); err != nil {
		return err
	}

	// Swap the parent and a link to the host directory until this returns.
	work, link := filepath.Join(root, "work"), filepath.Join(root, "link")
	if err := os.Symlink(host, link); err != nil {
		return err
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_ = unix.Renameat2(unix.AT_FDCWD, work, unix.AT_FDCWD, link, unix.RENAME_EXCHANGE)
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()

	// Mount repeatedly. A lookup that meets the link fails, which is fine.
	var mounted int
	for range 3000 {
		if _, err := bindMountTarget(source, root, "/work/dir", unix.MOUNT_ATTR_RDONLY); err == nil {
			mounted++
		}
		var st unix.Statfs_t
		if err := unix.Statfs(victim, &st); err != nil {
			return err
		}
		if st.Flags&unix.ST_RDONLY != 0 {
			return errors.New("the host mount became read-only after " + strconv.Itoa(mounted) + " mounts")
		}
	}
	if mounted == 0 {
		return errors.New("no mount ever succeeded")
	}
	return nil
}
