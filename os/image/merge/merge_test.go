package os_image_merge

import (
	"archive/tar"
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// makeTarCursor constructs an in-memory TarFSCursor for package-merge tests.
func makeTarCursor(t *testing.T, files map[string][]byte) *unixfs_tar.TarFSCursor {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
			ModTime:  time.Unix(1700000000, 0),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

// TestMergeAndDiffPackageTrees verifies zero-copy reference merging of ordered
// package trees and revision diffing between two merged roots.
func TestMergeAndDiffPackageTrees(t *testing.T) {
	// Merge v1 (base daemon + busybox) and v2 (adds tailscale, updates daemon).
	ctx := context.Background()
	v1Cur, err := MergePackageTrees([]unixfs.FSCursor{
		makeTarCursor(t, map[string][]byte{"usr/bin/spacewave": []byte("daemon-v1")}),
		makeTarCursor(t, map[string][]byte{"bin/busybox": []byte("bb-v1")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer v1Cur.Release()
	v2Cur, err := MergePackageTrees([]unixfs.FSCursor{
		makeTarCursor(t, map[string][]byte{"usr/bin/spacewave": []byte("daemon-v2")}),
		makeTarCursor(t, map[string][]byte{"bin/busybox": []byte("bb-v1")}),
		makeTarCursor(t, map[string][]byte{"usr/bin/tailscale": []byte("ts-v1")}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer v2Cur.Release()

	// Diff v1 against v2 and verify added, changed, and removed lists.
	v1H, err := unixfs.NewFSHandle(v1Cur)
	if err != nil {
		t.Fatal(err)
	}
	defer v1H.Release()
	v2H, err := unixfs.NewFSHandle(v2Cur)
	if err != nil {
		t.Fatal(err)
	}
	defer v2H.Release()
	diff, err := DiffPackageTrees(ctx, v1H, v2H)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(diff.Added, []string{"usr/bin/tailscale"}) {
		t.Fatalf("unexpected Added: %v", diff.Added)
	}
	if !slices.Equal(diff.Changed, []string{"usr/bin/spacewave"}) {
		t.Fatalf("unexpected Changed: %v", diff.Changed)
	}
	if len(diff.Removed) != 0 {
		t.Fatalf("expected no Removed, got %v", diff.Removed)
	}
}
