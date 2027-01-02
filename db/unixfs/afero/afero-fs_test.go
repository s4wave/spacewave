package unixfs_afero

import (
	"io"
	"os"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	"github.com/spf13/afero"
)

// newTestFS returns an Afero filesystem over an in-memory tree.
func newTestFS(t *testing.T) *AferoFS {
	// Open the root of an empty tree.
	t.Helper()
	bfs := memfs.New()
	if err := bfs.MkdirAll("./", 0o755); err != nil {
		t.Fatal(err)
	}
	cursor := unixfs_billy.NewBillyFSCursor(bfs, "")
	t.Cleanup(cursor.Release)
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(handle.Release)
	return NewAferoFS(t.Context(), handle, "", time.Time{})
}

// TestWriteFileTruncates checks that rewriting a file with shorter contents
// leaves none of the old ones.
func TestWriteFileTruncates(t *testing.T) {
	// Write the file twice.
	afs := newTestFS(t)
	for _, contents := range []string{"long old contents", "new"} {
		if err := afero.WriteFile(afs, "file", []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Only the second write remains.
	if got, err := afero.ReadFile(afs, "file"); err != nil || string(got) != "new" {
		t.Fatalf("read %q, %v", got, err)
	}
}

// TestSeekRefusesBadTargets checks that a refused seek keeps the position.
func TestSeekRefusesBadTargets(t *testing.T) {
	// Open a file at its middle.
	afs := newTestFS(t)
	if err := afero.WriteFile(afs, "file", []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := afs.Open("file")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Seek(6, io.SeekStart); err != nil {
		t.Fatal(err)
	}

	// Refuse a target before the start, then read from the middle.
	if _, err := f.Seek(-7, io.SeekCurrent); err == nil || err == io.EOF {
		t.Fatalf("seek = %v, want a refusal", err)
	}
	if got, err := io.ReadAll(f); err != nil || string(got) != "world" {
		t.Fatalf("read %q, %v", got, err)
	}
}

// TestReaddirEndsWithEOF checks that paging through a directory ends with
// io.EOF, which a caller's loop waits for.
func TestReaddirEndsWithEOF(t *testing.T) {
	// Fill and open a directory.
	afs := newTestFS(t)
	for _, name := range []string{"a", "b", "c"} {
		if err := afs.Mkdir(name, os.ModePerm); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := afs.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	// Read pages of two.
	for _, want := range []int{2, 1} {
		if infos, err := dir.Readdir(2); err != nil || len(infos) != want {
			t.Fatalf("page of %d entries, %v, want %d", len(infos), err, want)
		}
	}
	if infos, err := dir.Readdir(2); err != io.EOF || len(infos) != 0 {
		t.Fatalf("after the last page: %d entries, %v, want io.EOF", len(infos), err)
	}
}
