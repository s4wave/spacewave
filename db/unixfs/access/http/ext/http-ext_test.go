package unixfs_access_http_ext

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/andybalholm/brotli"
)

// openFiles is a file system that counts its open files.
type openFiles struct {
	http.FileSystem
	// open is the number of files opened and not closed.
	open int
}

// Open opens a file and counts it.
func (o *openFiles) Open(name string) (http.File, error) {
	f, err := o.FileSystem.Open(name)
	if err != nil {
		return nil, err
	}
	o.open++
	return &countedFile{File: f, files: o}, nil
}

// countedFile is a file counted by openFiles.
type countedFile struct {
	http.File
	files *openFiles
}

// Close closes the file and stops counting it.
func (c *countedFile) Close() error {
	c.files.open--
	return c.File.Close()
}

// TestFileServerExtClosesFiles checks that serving a compressed file, with and
// without decompressing it, closes every file it opens.
func TestFileServerExtClosesFiles(t *testing.T) {
	// Serve a brotli file.
	var compressed bytes.Buffer
	w := brotli.NewWriter(&compressed)
	if _, err := w.Write([]byte("contents")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	files := &openFiles{FileSystem: http.FS(fstest.MapFS{"app.js.br": {Data: compressed.Bytes()}})}
	handler := NewFileServerExt(files)

	// Request it from a client that reads brotli and one that does not.
	for _, encoding := range []string{"br", "gzip"} {
		req := httptest.NewRequest(http.MethodGet, "/app.js.br", nil)
		req.Header.Set("Accept-Encoding", encoding)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("%s: status %d with %d bytes", encoding, rec.Code, rec.Body.Len())
		}
		if files.open != 0 {
			t.Fatalf("%s: %d files left open", encoding, files.open)
		}
	}
}
