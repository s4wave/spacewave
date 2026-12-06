package boot

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// makeTestImageHandle builds a read-only FSHandle from a map of tar paths.
func makeTestImageHandle(t *testing.T, files map[string][]byte) *unixfs.FSHandle {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
			ModTime:  time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := unixfs.NewFSHandle(cur)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Release)
	return h
}

// TestStageBootSetIfChanged verifies that unchanged or absent /boot-set trees
// skip staging, while a changed /boot-set stages atomically and rolls back
// cleanly.
func TestStageBootSetIfChanged(t *testing.T) {
	// Prepare three image handles: no boot-set, v1 boot-set, and v2 boot-set.
	ctx := context.Background()
	noBoot := makeTestImageHandle(t, map[string][]byte{"workload": []byte("init")})
	v1 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v1"),
		"boot-set/initrd":  []byte("initrd-v1"),
	})
	v2 := makeTestImageHandle(t, map[string][]byte{
		"boot-set/bzImage": []byte("kernel-v2"),
		"boot-set/initrd":  []byte("initrd-v1"),
	})
	baseDir := t.TempDir()
	adapter, err := NewDirectoryBootSetAdapter(baseDir)
	if err != nil {
		t.Fatal(err)
	}

	// Absent /boot-set skips staging.
	if staged, err := StageBootSetIfChanged(ctx, v1, noBoot, adapter); err != nil || staged {
		t.Fatalf("expected absent boot-set skipped, got staged=%v err=%v", staged, err)
	}

	// Identical /boot-set skips staging.
	if staged, err := StageBootSetIfChanged(ctx, v1, v1, adapter); err != nil || staged {
		t.Fatalf("expected identical boot-set skipped, got staged=%v err=%v", staged, err)
	}

	// Changed /boot-set stages into <baseDir>/trial and rolls back cleanly.
	if staged, err := StageBootSetIfChanged(ctx, v1, v2, adapter); err != nil || !staged {
		t.Fatalf("expected changed boot-set staged, got staged=%v err=%v", staged, err)
	}
	got, err := os.ReadFile(filepath.Join(baseDir, "trial", "bzImage"))
	if err != nil || string(got) != "kernel-v2" {
		t.Fatalf("expected staged kernel-v2, got %q err=%v", string(got), err)
	}
	if err := adapter.RollbackBootSet(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "trial")); !os.IsNotExist(err) {
		t.Fatalf("expected trial dir removed on rollback, got %v", err)
	}
}
