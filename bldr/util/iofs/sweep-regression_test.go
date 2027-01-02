package iofs

import (
	"bytes"
	"io"
	"io/fs"
	"testing"
	"time"
)

// shortReadSeeker caps each Read call to 2 bytes to exercise io.ReaderAt compliance.
type shortReadSeeker struct {
	r *bytes.Reader
}

func (s *shortReadSeeker) Read(p []byte) (int, error) {
	if len(p) > 2 {
		p = p[:2]
	}
	return s.r.Read(p)
}

func (s *shortReadSeeker) Seek(offset int64, whence int) (int64, error) {
	return s.r.Seek(offset, whence)
}

func TestReadSeekerAtFillsBufferAcrossShortReads(t *testing.T) {
	t.Parallel()

	// ReadAt must fill the full requested slice even when Read returns short chunks.
	rsa := NewReadSeekerAt(&shortReadSeeker{r: bytes.NewReader([]byte("0123456789"))})
	buf := make([]byte, 6)
	n, err := rsa.ReadAt(buf, 2)
	if err != nil {
		t.Fatalf("ReadAt err = %v, want nil", err)
	}
	if n != 6 || string(buf) != "234567" {
		t.Fatalf("ReadAt got (%d, %q), want (6, %q)", n, string(buf), "234567")
	}
}

type nonSeekerFile struct {
	closed bool
}

func (f *nonSeekerFile) Stat() (fs.FileInfo, error) { return dummyFileInfo{}, nil }
func (f *nonSeekerFile) Read([]byte) (int, error)   { return 0, io.EOF }
func (f *nonSeekerFile) Close() error               { f.closed = true; return nil }

type dummyFileInfo struct{}

func (dummyFileInfo) Name() string       { return "f" }
func (dummyFileInfo) Size() int64        { return 0 }
func (dummyFileInfo) Mode() fs.FileMode  { return 0o444 }
func (dummyFileInfo) ModTime() time.Time { return time.Time{} }
func (dummyFileInfo) IsDir() bool        { return false }
func (dummyFileInfo) Sys() any           { return nil }

type singleFileFS struct {
	file fs.File
}

func (s singleFileFS) Open(string) (fs.File, error) { return s.file, nil }

func TestWritableFSOpenClosesNonSeekerFile(t *testing.T) {
	t.Parallel()

	// Rejecting a file that does not implement io.Seeker must close the opened handle.
	raw := &nonSeekerFile{}
	wfs := NewWritableFS(singleFileFS{file: raw})
	if _, err := wfs.Open("f"); err == nil {
		t.Fatal("expected error when opening non-Seeker file")
	}
	if !raw.closed {
		t.Fatal("WritableFS.Open leaked file handle on non-Seeker error")
	}
}
