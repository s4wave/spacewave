package guestbridge_test

import (
	"bytes"
	"context"
	stderrors "errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	"github.com/s4wave/spacewave/os/guestbridge/host"
)

// testMount is one mount a testMounter made.
type testMount struct {
	// target is where the guest was told to mount.
	target string
	// root is the served tree.
	root *unixfs.FSHandle
	// readOnly is the requested access mode.
	readOnly bool
	// stopped ends the mount as a dead FUSE server would.
	stopped chan struct{}
	// unmounted closes once the guest unmounts.
	unmounted chan struct{}
}

// Done closes when the mount stops by itself.
func (m *testMount) Done() <-chan struct{} { return m.stopped }

// Unmount records the unmount.
func (m *testMount) Unmount() error {
	close(m.unmounted)
	return nil
}

// testMounter hands each mount to the test in place of the guest kernel.
type testMounter struct {
	// mounts receives each UnixFS mount.
	mounts chan *testMount
	// tmpfs receives the target of each tmpfs mount.
	tmpfs chan string
	// err refuses every mount when it is set.
	err error
}

// MountUnixFS records a tree mount.
func (m *testMounter) MountUnixFS(_ context.Context, target string, root *unixfs.FSHandle, readOnly bool) (guest.Mounted, error) {
	if m.err != nil {
		return nil, m.err
	}
	mount := &testMount{
		target: target, root: root, readOnly: readOnly,
		stopped: make(chan struct{}), unmounted: make(chan struct{}),
	}
	m.mounts <- mount
	return mount, nil
}

// MountTmpfs records a tmpfs mount.
func (m *testMounter) MountTmpfs(target string, _ bool) error {
	if m.err == nil {
		m.tmpfs <- target
	}
	return m.err
}

// newTestMounter returns a mounter that accepts every mount.
func newTestMounter() *testMounter {
	return &testMounter{mounts: make(chan *testMount, 4), tmpfs: make(chan string, 4)}
}

// dialTestGuest serves a guest that mounts with mounter and returns a client.
func dialTestGuest(t *testing.T, mounter guest.Mounter) *host.Client {
	// Serve the guest on one end of a pipe.
	t.Helper()
	srv := guest.NewServer(nil, nil)
	srv.SetMounter(mounter)
	hostConn, guestConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.ServeRWC(ctx, guestConn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = guestConn.Close()
		<-served
	})

	// Connect the host to the other end.
	client, err := host.NewClient(t.Context(), hostConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// newBuildTree returns a writable cursor over a host directory that holds
// app/main.js with content, and the directory.
func newBuildTree(t *testing.T, content string) (unixfs.FSCursor, string) {
	// Write the build on the host.
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "main.js"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// Serve it through an opened root, as the runtimes do.
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	bfs, err := osfs.FromRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	return unixfs_billy.NewBillyFSCursor(bfs, ""), dir
}

// readTree reads the file at name through a mounted tree.
func readTree(ctx context.Context, root *unixfs.FSHandle, name string) (string, error) {
	// Open the file.
	file, _, err := root.LookupPath(ctx, name)
	if err != nil {
		return "", err
	}
	defer file.Release()

	// Read all of it, however many calls that takes.
	size, err := file.GetSize(ctx)
	if err != nil {
		return "", err
	}
	data := make([]byte, size)
	for off := int64(0); off < int64(size); {
		n, err := file.ReadAt(ctx, off, data[off:])
		if n == 0 && err != nil {
			return "", err
		}
		off += n
	}
	return string(data), nil
}

// waitClosed fails unless ch closes soon.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// TestMountUnixFS mounts a build into a guest and checks that the guest reads all
// of it, cannot write to a read-only tree, and loses it when the host closes the
// mount.
func TestMountUnixFS(t *testing.T) {
	// Mount a build larger than one frame.
	ctx := t.Context()
	mounter := newTestMounter()
	client := dialTestGuest(t, mounter)
	build := strings.Repeat("console.log('build')\n", 20_000)
	cursor, dir := newBuildTree(t, build)
	mount, err := client.MountUnixFS(ctx, "/app", cursor, true)
	if err != nil {
		t.Fatalf("MountUnixFS: %v", err)
	}
	got := <-mounter.mounts
	if got.target != "/app" || !got.readOnly {
		t.Fatalf("guest mounted %s readOnly=%v, want /app read-only", got.target, got.readOnly)
	}

	// Read it from the guest.
	if data, err := readTree(ctx, got.root, "app/main.js"); err != nil || data != build {
		t.Fatalf("guest read %d bytes, %v, want %d", len(data), err, len(build))
	}

	// The host refuses a write even when the guest's kernel lets it through.
	file, _, err := got.root.LookupPath(ctx, "app/main.js")
	if err != nil {
		t.Fatal(err)
	}
	if err := stderrors.Join(file.WriteAt(ctx, 0, []byte("tampered"), time.Now()), file.Sync(ctx)); err == nil {
		t.Fatal("guest wrote to a read-only mount")
	}
	file.Release()
	if err := got.root.Mknod(ctx, true, []string{"new"}, unixfs.NewFSCursorNodeType_File(), 0o644, time.Now()); err == nil {
		t.Fatal("guest created a file in a read-only mount")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "app", "main.js")); err != nil || !bytes.Equal(data, []byte(build)) {
		t.Fatalf("host build changed: %d bytes, %v", len(data), err)
	}

	// Closing the mount unmounts it in the guest and leaves the connection up.
	mount.Close()
	waitClosed(t, got.unmounted, "the guest to unmount")
	if _, err := client.Ping(ctx, "after"); err != nil {
		t.Fatalf("Ping after unmount: %v", err)
	}
}

// TestMountWritable checks that a guest can write to a mount that allows it.
func TestMountWritable(t *testing.T) {
	// Mount a tree for writing.
	ctx := t.Context()
	mounter := newTestMounter()
	client := dialTestGuest(t, mounter)
	cursor, dir := newBuildTree(t, "before")
	mount, err := client.MountUnixFS(ctx, "/work", cursor, false)
	if err != nil {
		t.Fatalf("MountUnixFS: %v", err)
	}
	defer mount.Close()

	// Write from the guest and read the change on the host.
	file, _, err := (<-mounter.mounts).root.LookupPath(ctx, "app/main.js")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Release()
	if err := stderrors.Join(file.WriteAt(ctx, 0, []byte("after!"), time.Now()), file.Sync(ctx)); err != nil {
		t.Fatalf("write from the guest: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "app", "main.js")); err != nil || string(data) != "after!" {
		t.Fatalf("host file = %q, %v, want the guest's write", data, err)
	}
}

// TestMountRefused checks that the host learns why a guest did not mount, and
// that a bad target never reaches the guest.
func TestMountRefused(t *testing.T) {
	// The guest's mount fails.
	ctx := t.Context()
	cursor, _ := newBuildTree(t, "build")
	failing := newTestMounter()
	failing.err = errors.New("no fuse device")
	client := dialTestGuest(t, failing)
	if _, err := client.MountUnixFS(ctx, "/app", cursor, true); !errors.Is(err, host.ErrMountRefused) || !strings.Contains(err.Error(), "no fuse device") {
		t.Fatalf("MountUnixFS = %v, want ErrMountRefused with the guest's reason", err)
	}
	if err := client.MountTmpfs(ctx, "/tmp", false); !errors.Is(err, host.ErrMountRefused) || !strings.Contains(err.Error(), "no fuse device") {
		t.Fatalf("MountTmpfs = %v, want ErrMountRefused with the guest's reason", err)
	}

	// The guest cannot mount at all.
	if _, err := dialTestGuest(t, nil).MountUnixFS(ctx, "/app", cursor, true); !errors.Is(err, host.ErrMountRefused) {
		t.Fatalf("MountUnixFS without a mounter = %v, want ErrMountRefused", err)
	}

	// Bad targets are refused on the host.
	mounter := newTestMounter()
	client = dialTestGuest(t, mounter)
	for _, target := range []string{"", "/", "app", "/app/../etc", "/app/"} {
		if _, err := client.MountUnixFS(ctx, target, cursor, true); !errors.Is(err, guestbridge.ErrMountTarget) {
			t.Fatalf("MountUnixFS(%q) = %v, want ErrMountTarget", target, err)
		}
		if err := client.MountTmpfs(ctx, target, true); !errors.Is(err, guestbridge.ErrMountTarget) {
			t.Fatalf("MountTmpfs(%q) = %v, want ErrMountTarget", target, err)
		}
	}
	if len(mounter.mounts) != 0 || len(mounter.tmpfs) != 0 {
		t.Fatal("a refused target reached the guest's mounter")
	}
}

// TestMountEnds checks each way a mount can end by itself.
func TestMountEnds(t *testing.T) {
	// A second mount at the same target replaces the first.
	ctx := t.Context()
	mounter := newTestMounter()
	client := dialTestGuest(t, mounter)
	oldCursor, _ := newBuildTree(t, "old")
	newCursor, _ := newBuildTree(t, "new")
	first, err := client.MountUnixFS(ctx, "/app", oldCursor, true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.MountUnixFS(ctx, "/app", newCursor, true)
	if err != nil {
		t.Fatal(err)
	}
	waitClosed(t, first.Done(), "the replaced mount to end")
	waitClosed(t, (<-mounter.mounts).unmounted, "the replaced mount to unmount")
	live := <-mounter.mounts
	if data, err := readTree(ctx, live.root, "app/main.js"); err != nil || data != "new" {
		t.Fatalf("replacement reads %q, %v, want new", data, err)
	}

	// The host learns that the guest's mount stopped.
	close(live.stopped)
	waitClosed(t, second.Done(), "the stopped mount to end")
	if err := second.Err(); !errors.Is(err, host.ErrMountRefused) || !strings.Contains(err.Error(), "mount stopped") {
		t.Fatalf("Err = %v, want the guest's reason", err)
	}

	// Losing the connection ends the mount on both sides.
	third, err := client.MountUnixFS(ctx, "/app", newCursor, true)
	if err != nil {
		t.Fatal(err)
	}
	live = <-mounter.mounts
	_ = client.Close()
	waitClosed(t, live.unmounted, "the guest to unmount after the connection dropped")
	waitClosed(t, third.Done(), "the host to stop serving after the connection dropped")
}

// TestMountTmpfs checks that a tmpfs request reaches the guest's mounter.
func TestMountTmpfs(t *testing.T) {
	mounter := newTestMounter()
	if err := dialTestGuest(t, mounter).MountTmpfs(t.Context(), "/scratch", false); err != nil {
		t.Fatalf("MountTmpfs: %v", err)
	}
	if target := <-mounter.tmpfs; target != "/scratch" {
		t.Fatalf("guest mounted tmpfs at %s, want /scratch", target)
	}
}
