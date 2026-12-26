package os_container

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// TestWritableOverlayFSCursorOverS4FS verifies that NewWritableRootCursor
// layers an in-memory CoW upper cursor over a read-only lower tar cursor and
// serves read/write operations through s4fs.Server without mutating the lower
// layer or copying files to host temp directories.
func TestWritableOverlayFSCursorOverS4FS(t *testing.T) {
	// Build a read-only tar root cursor with one base file.
	ctx := t.Context()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	baseBody := []byte("immutable-lower-content\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "base.txt",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(baseBody)),
		ModTime:  time.Unix(1700000000, 0),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(baseBody); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	lower, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}

	// Wrap lower in a writable CoW OverlayFSCursor and serve via s4fs in RW mode.
	overlayRoot, upper, err := NewWritableRootCursor(lower, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer overlayRoot.Release()
	srv, err := unixfs_s4fs.NewServer(overlayRoot, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.SetReadOnly(false)
	gen := srv.Generation()

	// Read the lower file through the s4fs server.
	lookupBase := srv.Handle(ctx, unixfs_s4fs.Request{
		ID:    1,
		Gen:   gen,
		Op:    unixfs_s4fs.OpLookup,
		Inode: unixfs_s4fs.RootInode,
		Name:  "base.txt",
	})
	if lookupBase.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("lookup base.txt failed: %+v", lookupBase)
	}
	readBase := srv.Handle(ctx, unixfs_s4fs.Request{
		ID:     2,
		Gen:    gen,
		Op:     unixfs_s4fs.OpReadPage,
		Inode:  lookupBase.Inode,
		Offset: 0,
		Size:   64,
	})
	if readBase.Err != unixfs_s4fs.ErrOK || string(readBase.Data) != string(baseBody) {
		t.Fatalf("unexpected base.txt content: %+v", readBase)
	}

	// Create and write a new file through s4fs; verify it lands in upper only.
	created := srv.Handle(ctx, unixfs_s4fs.Request{
		ID:    3,
		Gen:   gen,
		Op:    unixfs_s4fs.OpCreate,
		Inode: unixfs_s4fs.RootInode,
		Name:  "overlay.txt",
		Mode:  0o644,
	})
	if created.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("create overlay.txt failed: %+v", created)
	}
	written := srv.Handle(ctx, unixfs_s4fs.Request{
		ID:     4,
		Gen:    gen,
		Op:     unixfs_s4fs.OpWritePage,
		Inode:  created.Inode,
		Offset: 0,
		Data:   []byte("cow-delta"),
	})
	if written.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("write overlay.txt failed: %+v", written)
	}
	readOverlay := srv.Handle(ctx, unixfs_s4fs.Request{
		ID:     5,
		Gen:    gen,
		Op:     unixfs_s4fs.OpReadPage,
		Inode:  created.Inode,
		Offset: 0,
		Size:   64,
	})
	if readOverlay.Err != unixfs_s4fs.ErrOK || string(readOverlay.Data) != "cow-delta" {
		t.Fatalf("unexpected overlay.txt readback: %+v", readOverlay)
	}

	// Confirm the new file exists in upper and never mutated lower.
	upperOps, err := upper.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := upperOps.Lookup(ctx, "overlay.txt"); err != nil {
		t.Fatalf("expected overlay.txt in upper cursor: %v", err)
	}
	lowerOps, err := lower.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lowerOps.Lookup(ctx, "overlay.txt"); err == nil {
		t.Fatal("overlay.txt leaked into immutable lower cursor")
	}
}

// TestReadOnlyTree checks that a read-only mount has a mountpoint for each mount
// below it, keeps its own files and does not change its source.
func TestReadOnlyTree(t *testing.T) {
	// Serve a tree with one file in a directory.
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	if err := tw.WriteHeader(&tar.Header{Name: "web/index.ts", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	lower, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}

	// Mount a directory, a tmpfs and a file below it, and others beside it.
	socket := filepath.Join(t.TempDir(), "socket")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mount := &MountSpec{Target: "/work", Cursor: lower, ReadOnly: true}
	tree, err := readOnlyTree(mount, []MountSpec{
		{Target: "/work/web/node_modules", Source: t.TempDir()},
		{Target: "/work/tmp", Tmpfs: true},
		{Target: "/work/run/socket", Source: socket},
		{Target: "/workshop", Tmpfs: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Find each mountpoint with its type, beside the tree's own file.
	root, err := unixfs.NewFSHandle(tree)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	for name, dir := range map[string]bool{
		"web/node_modules": true, "tmp": true, "run/socket": false, "web/index.ts": false,
	} {
		node, _, err := root.LookupPath(t.Context(), name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		kind, err := node.GetNodeType(t.Context())
		node.Release()
		if err != nil || kind.GetIsDirectory() != dir {
			t.Errorf("%s: directory = %v, %v", name, kind.GetIsDirectory(), err)
		}
	}

	// Leave the source as it was, and serve it directly without mounts below it.
	ops, err := lower.GetCursorOps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ops.Lookup(t.Context(), "tmp"); err == nil {
		t.Error("a mountpoint reached the source")
	}
	if tree, err := readOnlyTree(mount, []MountSpec{{Target: "/workshop", Tmpfs: true}}); err != nil || tree != lower {
		t.Errorf("tree without mounts below it = %v, %v", tree, err)
	}
}

// TestContainerSpecValidation verifies WorkDir, Mounts, and default NET_NONE.
func TestContainerSpecValidation(t *testing.T) {
	// Default spec uses NET_NONE (ShareHostNetwork == false) and writable CoW.
	spec := &ContainerSpec{
		Name:       "check",
		Image:      "oci://local/test",
		WorkDir:    "/work",
		Env:        []string{"A=1"},
		Entrypoint: []string{"/bin/sh"},
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	if spec.ShareHostNetwork || spec.ReadOnlyRoot {
		t.Fatal("expected NET_NONE and writable CoW overlay by default")
	}

	// Relative WorkDir must be rejected.
	bad := *spec
	bad.WorkDir = "relative/path"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected relative workdir to be rejected")
	}
}
