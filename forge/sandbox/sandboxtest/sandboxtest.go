// Package sandboxtest builds root filesystems for sandbox tests, and reads and
// writes files in the overlays that sandboxes run on.
package sandboxtest

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// fileTime is the modification time of every file this package writes.
var fileTime = time.Unix(1_700_000_000, 0)

// TarRoot returns a read-only root holding files by name. A name that ends in
// a slash is an empty directory. The caller releases the cursor.
func TarRoot(t testing.TB, files map[string]string) unixfs.FSCursor {
	// Write each entry into an in-memory archive.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		body := files[name]
		hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: fileTime}
		if strings.HasSuffix(name, "/") {
			hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}

	// Open the archive as a cursor.
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("NewTarFSCursor: %v", err)
	}
	return cur
}

// WriteFile creates or replaces the file name in the directory at cursor.
func WriteFile(ctx context.Context, cursor unixfs.FSCursor, name, content string) error {
	// Remove an existing file. Removing it can replace the cursor's ops.
	ops, err := resolveOps(ctx, cursor)
	if err != nil {
		return err
	}
	_ = ops.Remove(ctx, []string{name}, fileTime)
	ops, err = resolveOps(ctx, cursor)
	if err != nil {
		return err
	}

	// Create the file with its content.
	return ops.MknodWithContent(
		ctx,
		name,
		unixfs.NewFSCursorNodeType_File(),
		int64(len(content)),
		strings.NewReader(content),
		0o644,
		fileTime,
	)
}

// MustWriteFile fails t when WriteFile returns an error.
func MustWriteFile(t testing.TB, ctx context.Context, cursor unixfs.FSCursor, name, content string) {
	t.Helper()
	if err := WriteFile(ctx, cursor, name, content); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// ReadFile returns the content of the file name in the directory at cursor.
func ReadFile(ctx context.Context, cursor unixfs.FSCursor, name string) (string, error) {
	// Open the file.
	ops, err := resolveOps(ctx, cursor)
	if err != nil {
		return "", err
	}
	child, err := ops.Lookup(ctx, name)
	if err != nil {
		return "", err
	}
	defer child.Release()
	childOps, err := resolveOps(ctx, child)
	if err != nil {
		return "", err
	}

	// Read to its end.
	var out bytes.Buffer
	buf := make([]byte, 4096)
	for {
		n, err := childOps.ReadAt(ctx, int64(out.Len()), buf)
		out.Write(buf[:n])
		if err == io.EOF {
			return out.String(), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// MustReadFile fails t when ReadFile returns an error.
func MustReadFile(t testing.TB, ctx context.Context, cursor unixfs.FSCursor, name string) string {
	t.Helper()
	got, err := ReadFile(ctx, cursor, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return got
}

// resolveOps follows proxy cursors to the ops of the node they stand for.
func resolveOps(ctx context.Context, cursor unixfs.FSCursor) (unixfs.FSCursorOps, error) {
	for {
		proxy, err := cursor.GetProxyCursor(ctx)
		if err != nil {
			return nil, err
		}
		if proxy == nil {
			return cursor.GetCursorOps(ctx)
		}
		cursor = proxy
	}
}
