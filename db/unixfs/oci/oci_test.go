package unixfs_oci

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
)

// buildTestTar creates an in-memory tar archive from name->content entries.
func buildTestTar(t *testing.T, files map[string][]byte) []byte {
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
	return buf.Bytes()
}

// TestRemoteOCILayerStackRangeReads verifies that stacking two remote tar
// layers resolves upper overrides and transfers only the requested file bytes
// plus tar headers, leaving large untouched files un-downloaded.
func TestRemoteOCILayerStackRangeReads(t *testing.T) {
	// Build two tar layers, each holding a 128 KiB untouched file plus small files.
	bigBlob := bytes.Repeat([]byte("A"), 128*1024)
	layer1Bytes := buildTestTar(t, map[string][]byte{
		"big1.bin":       bigBlob,
		"etc/config.txt": []byte("v1"),
		"etc/base.txt":   []byte("from-base"),
	})
	layer2Bytes := buildTestTar(t, map[string][]byte{
		"big2.bin":       bigBlob,
		"etc/config.txt": []byte("v2-override"),
	})

	// Serve both layers with HTTP Range support via http.ServeContent.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/layer1.tar":
			http.ServeContent(w, r, "layer1.tar", time.Unix(1700000000, 0), bytes.NewReader(layer1Bytes))
		case "/layer2.tar":
			http.ServeContent(w, r, "layer2.tar", time.Unix(1700000000, 0), bytes.NewReader(layer2Bytes))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Mount both remote layers and compose them bottom-to-top.
	c1, r1, err := NewRemoteTarLayer(srv.Client(), srv.URL+"/layer1.tar", int64(len(layer1Bytes)), nil)
	if err != nil {
		t.Fatal(err)
	}
	c2, r2, err := NewRemoteTarLayer(srv.Client(), srv.URL+"/layer2.tar", int64(len(layer2Bytes)), nil)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := NewLayerStackCursor([]unixfs.FSCursor{c1, c2})
	if err != nil {
		t.Fatal(err)
	}
	defer stack.Release()

	// Read the overridden file and the base file through FSHandle.
	ctx := context.Background()
	handle, err := unixfs.NewFSHandle(stack)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()
	readFile := func(path string) string {
		t.Helper()
		f, _, err := handle.LookupPath(ctx, path)
		if err != nil {
			t.Fatalf("lookup %s: %v", path, err)
		}
		defer f.Release()
		sz, err := f.GetSize(ctx)
		if err != nil {
			t.Fatalf("size %s: %v", path, err)
		}
		data := make([]byte, sz)
		n, err := f.ReadAt(ctx, 0, data)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(data[:n])
	}
	if got := readFile("etc/config.txt"); got != "v2-override" {
		t.Fatalf("expected v2-override, got %q", got)
	}
	if got := readFile("etc/base.txt"); got != "from-base" {
		t.Fatalf("expected from-base, got %q", got)
	}

	// Verify the two 128 KiB untouched files were never fetched over HTTP.
	fetched := r1.BytesFetched() + r2.BytesFetched()
	if fetched >= 32*1024 {
		t.Fatalf("expected on-demand range reads under 32 KiB, fetched %d bytes", fetched)
	}
}
