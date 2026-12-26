package unixfs_scratch

import (
	"errors"
	"io/fs"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/util"
)

func TestSplitPOSIXDeterministic(t *testing.T) {
	if got := split("a\\b"); !slices.Equal(got, []string{"a\\b"}) {
		t.Fatalf("split(a\\b) = %q, want [a\\b]", got)
	}
	if got := split("dir/a\\b"); !slices.Equal(got, []string{"dir", "a\\b"}) {
		t.Fatalf("split(dir/a\\b) = %q, want [dir a\\b]", got)
	}

	f, _ := newTestFS(t)
	if err := util.WriteFile(f, "a\\b", []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := f.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "a\\b" || entries[0].IsDir() {
		t.Fatalf("root entries = %v, want single file a\\b", entries)
	}
}

type failingDataFS struct {
	billy.Filesystem
	openErr  error
	writeErr error
	statErr  error
}

type failingDataFile struct {
	billy.File
	writeErr error
}

func (f *failingDataFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *failingDataFS) OpenFile(filename string, flag int, perm fs.FileMode) (billy.File, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	inner, err := f.Filesystem.OpenFile(filename, flag, perm)
	if err != nil {
		return nil, err
	}
	return &failingDataFile{File: inner, writeErr: f.writeErr}, nil
}

func (f *failingDataFS) Stat(filename string) (fs.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.Filesystem.Stat(filename)
}

func TestStorageErrorsClassified(t *testing.T) {
	now := time.Unix(1234, 0)

	t.Run("open ENOSPC", func(t *testing.T) {
		sfs := newWithDataStore(now, &failingDataFS{Filesystem: memfs.New(), openErr: syscall.ENOSPC}, nil)
		_, err := sfs.Create("file.txt")
		if !IsStorageError(err) || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("Create err = %v, want StorageError wrapping ENOSPC", err)
		}
	})

	t.Run("write ENOSPC", func(t *testing.T) {
		sfs := newWithDataStore(now, &failingDataFS{Filesystem: memfs.New(), writeErr: syscall.ENOSPC}, nil)
		f, err := sfs.Create("file.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write([]byte("hello"))
		if !IsStorageError(err) || !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("Write err = %v, want StorageError wrapping ENOSPC", err)
		}
		_ = f.Close()
	})

	t.Run("stat IO failure", func(t *testing.T) {
		ioErr := errors.New("temp dir io error")
		sfs := newWithDataStore(now, &failingDataFS{Filesystem: memfs.New(), statErr: ioErr}, nil)
		f, err := sfs.Create("file.txt")
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		_, err = sfs.Stat("file.txt")
		if !IsStorageError(err) || !errors.Is(err, ioErr) {
			t.Fatalf("Stat err = %v, want StorageError wrapping ioErr", err)
		}
	})
}
