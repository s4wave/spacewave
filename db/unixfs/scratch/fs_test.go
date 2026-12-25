package unixfs_scratch

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
)

// newTestFS creates an FS whose writes happen at the returned time.
func newTestFS(t *testing.T) (*FS, time.Time) {
	t.Helper()
	now := time.Unix(1234, 0)
	f, err := New(now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f, now
}

// TestFSStoresExactMetadata checks that names, permissions and times are the
// ones the caller gave, whatever this device would do with them.
func TestFSStoresExactMetadata(t *testing.T) {
	// Write two names that some devices treat as one.
	f, now := newTestFS(t)
	files := map[string]fs.FileMode{"dir/a": 0o666, "dir/A": 0o755, "none": 0}
	for name, perm := range files {
		if err := util.WriteFile(f, name, []byte(name), perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.MkdirAll("open", 0o777); err != nil {
		t.Fatal(err)
	}

	// Read each one back.
	files["open"] = fs.ModeDir | 0o777
	for name, mode := range files {
		info, err := f.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != mode || !info.ModTime().Equal(now) || info.Sys() != nil {
			t.Fatalf("%s: mode %v at %v", name, info.Mode(), info.ModTime())
		}
		if mode.IsDir() {
			continue
		}
		data, err := util.ReadFile(f, name)
		if err != nil || string(data) != name || info.Size() != int64(len(name)) {
			t.Fatalf("%s: %q of size %d, %v", name, data, info.Size(), err)
		}
	}

	// A set time lasts until the next write.
	past := now.Add(-time.Hour)
	if err := f.Chtimes("none", past, past); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat("none"); err != nil || !info.ModTime().Equal(past) {
		t.Fatalf("set time: %v %v", info, err)
	}
	if err := util.WriteFile(f, "none", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Stat("none"); err != nil || !info.ModTime().Equal(now) || info.Size() != 0 {
		t.Fatalf("written again: %v %v", info, err)
	}
}

// TestFSLinksLeadNowhere checks that a link keeps its target and reaches neither
// a file of the device nor another entry.
func TestFSLinksLeadNowhere(t *testing.T) {
	// Link to a file of the device and to a directory of the filesystem.
	f, _ := newTestFS(t)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := util.WriteFile(f, "dir/file", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"out": secret, "in": "./dir//"}
	for name, target := range links {
		if err := f.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}

	// Read the targets, and fail to follow them.
	for name, target := range links {
		if got, err := f.Readlink(name); err != nil || got != target {
			t.Fatalf("%s leads to %q: %v", name, got, err)
		}
		if info, err := f.Lstat(name); err != nil || info.Mode() != fs.ModeSymlink {
			t.Fatalf("lstat %s: %v %v", name, info, err)
		}
		if _, err := f.Open(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("open %s: %v", name, err)
		}
		if _, err := f.Stat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("stat %s: %v", name, err)
		}
		if _, err := f.Create(name); err == nil {
			t.Fatalf("wrote through %s", name)
		}
	}
	if _, err := f.Lstat("in/file"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("passed through a link: %v", err)
	}
	if err := util.WriteFile(f, "in/new", nil, 0o644); err == nil {
		t.Fatal("wrote through a linked directory")
	}
}

// TestFSMovesAndRemoves checks that no operation drops entries silently.
func TestFSMovesAndRemoves(t *testing.T) {
	// Refuse to remove a directory with entries, or the root.
	f, _ := newTestFS(t)
	if err := util.WriteFile(f, "a/file", []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("a"); err == nil {
		t.Fatal("removed a directory with entries")
	}
	if err := f.Remove("."); err == nil {
		t.Fatal("removed the root")
	}

	// Refuse to move a directory into itself.
	if err := f.Rename("a", "a/b"); err == nil {
		t.Fatal("moved a directory into itself")
	}

	// Move the directory, then remove what is in it and the directory.
	if err := f.Rename("a", "b/c"); err != nil {
		t.Fatal(err)
	}
	if data, err := util.ReadFile(f, "b/c/file"); err != nil || string(data) != "one" {
		t.Fatalf("moved file: %q %v", data, err)
	}
	for _, name := range []string{"b/c/file", "b/c"} {
		if err := f.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := f.ReadDir("b"); err != nil || len(entries) != 0 {
		t.Fatalf("entries left: %v %v", entries, err)
	}
}
