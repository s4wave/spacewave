package unixfs_billy_test

import (
	"io"
	"testing"
)

// TestBillyFSFileSeekRefusesBadTargets checks that a refused seek reports an
// error and leaves the file position alone.
func TestBillyFSFileSeekRefusesBadTargets(t *testing.T) {
	// Write a file and move to its middle.
	bfs, _ := newTestBillyFS(t)
	f, err := bfs.Create("file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("hello world")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(6, io.SeekStart); err != nil {
		t.Fatal(err)
	}

	// Refuse targets before the start and an unknown whence.
	for _, seek := range []struct {
		offset int64
		whence int
	}{{-1, io.SeekStart}, {-7, io.SeekCurrent}, {-12, io.SeekEnd}, {0, 9}} {
		if _, err := f.Seek(seek.offset, seek.whence); err == nil || err == io.EOF {
			t.Fatalf("seek %+v = %v, want a refusal", seek, err)
		}
	}

	// The next read starts where the last good seek put it.
	buf := make([]byte, 5)
	if n, err := f.Read(buf); err != nil || string(buf[:n]) != "world" {
		t.Fatalf("read %q, %v", buf[:n], err)
	}
}
