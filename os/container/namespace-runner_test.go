package os_container

import (
	"archive/tar"
	"bytes"
	"context"
	"testing"
	"time"

	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	"github.com/s4wave/spacewave/os/boot"
)

// TestNamespaceRunnerServesS4FSRoot verifies that NamespaceRunner validates a
// container spec and serves its root filesystem through s4fs without Docker.
func TestNamespaceRunnerServesS4FSRoot(t *testing.T) {
	// Build a minimal tar-backed root cursor representing a container image.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte("#!/bin/sh\necho ok\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "entrypoint.sh",
		Typeflag: tar.TypeReg,
		Mode:     0o755,
		Size:     int64(len(body)),
		ModTime:  time.Unix(1700000000, 0),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}

	// Construct NamespaceRunner with a direct /data mount and read via s4fs.
	spec := &ContainerSpec{
		Name:       "gitea",
		Image:      "oci://ghcr.io/go-gitea/gitea:1.25.5",
		Entrypoint: []string{"/entrypoint.sh"},
		Mounts: []MountSpec{
			{Source: "/data/gitea", Target: "/var/lib/gitea", Mode: boot.DataMountDirect},
		},
	}
	runner, err := NewNamespaceRunner(spec, cur, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	gen := runner.Server().Generation()
	ctx := context.Background()
	lookup := runner.Server().Handle(ctx, unixfs_s4fs.Request{
		ID:    1,
		Gen:   gen,
		Op:    unixfs_s4fs.OpLookup,
		Inode: unixfs_s4fs.RootInode,
		Name:  "entrypoint.sh",
	})
	if lookup.Err != unixfs_s4fs.ErrOK {
		t.Fatalf("expected ErrOK lookup, got %+v", lookup)
	}
	page := runner.Server().Handle(ctx, unixfs_s4fs.Request{
		ID:     2,
		Gen:    gen,
		Op:     unixfs_s4fs.OpReadPage,
		Inode:  lookup.Inode,
		Offset: 0,
		Size:   64,
	})
	if page.Err != unixfs_s4fs.ErrOK || string(page.Data) != string(body) {
		t.Fatalf("unexpected entrypoint page %+v", page)
	}
}
