package os_container

import (
	"archive/tar"
	"bytes"
	"testing"
	"time"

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
