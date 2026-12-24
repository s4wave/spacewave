//go:build linux

package os_container

import (
	"os"
	"path/filepath"
	"runtime"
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
		at.close()
		if want := filepath.Join(root, test.want); at.path != want {
			t.Errorf("%s resolved to %s, want %s", test.target, at.path, want)
		}
	}

	// Nothing was created on the host side.
	entries, err := os.ReadDir(host)
	if err != nil || len(entries) != 0 {
		t.Fatalf("host directory has %v, %v", entries, err)
	}
}

// TestBindMountTargetSharesSource binds a directory at a linked target and
// checks that both sides share content, that read-only holds, and that the
// source's nosuid and nodev flags stay. It needs the right to mount, which
// "unshare -Urm" grants.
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
	const flags = unix.MS_NOSUID | unix.MS_NODEV
	if err := unix.Mount("tmpfs", base, "tmpfs", flags, ""); err != nil {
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

	// Mount it writable, then read-only.
	for _, readOnly := range []bool{false, true} {
		mount, err := bindMountTarget(source, root, "/work/cache", readOnly)
		if err != nil {
			t.Fatal(err)
		}
		err = os.WriteFile(filepath.Join(root, "real/cache/entry"), []byte("x"), 0o600)
		if (err != nil) != readOnly {
			t.Errorf("write with readOnly=%v = %v", readOnly, err)
		}
		if _, err := os.Stat(filepath.Join(source, "entry")); err != nil {
			t.Errorf("source does not share the mount: %v", err)
		}
		var st unix.Statfs_t
		if err := unix.Statfs(mount.target, &st); err != nil || st.Flags&flags != flags {
			t.Errorf("mount flags with readOnly=%v = %#x, %v", readOnly, st.Flags, err)
		}
		if err := mount.unmount(); err != nil {
			t.Fatal(err)
		}
	}
}
