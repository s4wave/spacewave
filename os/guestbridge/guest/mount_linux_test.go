//go:build linux

package guest

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/s4wave/spacewave/os/guestbridge/host"
)

// TestMountKernel mounts a tree through the real kernel and checks that another
// process reads it, that writes to it fail, and that it is gone after the host
// closes it.
func TestMountKernel(t *testing.T) {
	// An unprivileged FUSE mount needs the device and the setuid helper.
	if f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0); err != nil {
		t.Skipf("no usable /dev/fuse: %v", err)
	} else {
		_ = f.Close()
	}
	if _, err := exec.LookPath("fusermount3"); err != nil && os.Geteuid() != 0 {
		t.Skip("no fusermount3")
	}

	// Connect a host to a guest that mounts with FUSE.
	ctx := t.Context()
	hostConn, guestConn := net.Pipe()
	serveCtx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = NewServer(nil, nil).ServeRWC(serveCtx, guestConn)
	}()
	defer func() {
		cancel()
		_ = guestConn.Close()
		<-served
	}()
	client, err := host.NewClient(ctx, hostConn)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Mount a host directory at a path that does not exist yet.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "main.js"), []byte("build 1"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bfs, err := osfs.FromRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "srv", "app")
	mount, err := client.MountUnixFS(ctx, target, unixfs_billy.NewBillyFSCursor(bfs, ""), true)
	if err != nil {
		t.Fatalf("MountUnixFS: %v", err)
	}
	if !isMountpoint(target) {
		t.Fatalf("%s is not a mountpoint", target)
	}

	// Read it from another process, as the sandboxed app would.
	readCtx, cancelRead := context.WithTimeout(ctx, 20*time.Second)
	defer cancelRead()
	out, err := exec.CommandContext(readCtx, "cat", filepath.Join(target, "main.js")).CombinedOutput()
	if err != nil || string(out) != "build 1" {
		t.Fatalf("cat = %q, %v, want build 1", out, err)
	}

	// The kernel refuses writes.
	if err := os.WriteFile(filepath.Join(target, "main.js"), []byte("tampered"), 0o644); err == nil {
		t.Fatal("wrote through a read-only mount")
	}
	if err := os.WriteFile(filepath.Join(target, "new"), nil, 0o644); err == nil {
		t.Fatal("created a file in a read-only mount")
	}

	// Closing the mount leaves an empty directory even while a file is open.
	held, err := os.Open(filepath.Join(target, "main.js"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	mount.Close()
	deadline := time.Now().Add(10 * time.Second)
	for isMountpoint(target) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still mounted", target)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("ReadDir after close = %v, %v, want an empty directory", entries, err)
	}
}
