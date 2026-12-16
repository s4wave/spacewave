package common

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// fileFD returns the descriptor h's file writes back through and the
// descriptors it retired, read under the table's mtx.
func fileFD(h *fileHold) (*os.File, []*os.File) {
	h.table.mtx.Lock()
	defer h.table.mtx.Unlock()
	return h.file.fd, append([]*os.File(nil), h.file.retired...)
}

// sameAsPath reports whether fd names the file now at path.
func sameAsPath(t *testing.T, fd *os.File, path string) bool {
	t.Helper()

	// Identify the file at the path and the file fd names.
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(got, want)
}

// TestWriteBackReopensReplacedFile replaces the file at a held path, by
// renaming it or by removing it, and creates a new file there, as another
// process does. The next writeBack must reopen the descriptor onto the new
// file and retire, not close, the old descriptor.
func TestWriteBackReopensReplacedFile(t *testing.T) {
	for name, replace := range map[string]func(path string) error{
		"rename": func(path string) error { return os.Rename(path, path+".old") },
		"unlink": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			// Hold a file and write it back, which opens its descriptor.
			path := filepath.Join(t.TempDir(), "replaced.db")
			if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			table := newFileTable()
			h := table.hold(path)
			h.writeBack(path)
			old, _ := fileFD(h)
			if old == nil || !sameAsPath(t, old, path) {
				t.Fatal("the first writeBack did not open the file at the path")
			}

			// Replace the file at the path with a new one.
			if err := replace(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("new"), 0o644); err != nil {
				t.Fatal(err)
			}
			if sameAsPath(t, old, path) {
				t.Fatal("the new file at the path is the old file")
			}

			// The next writeBack names the new file, and keeps the old
			// descriptor open and retired.
			h.writeBack(path)
			fd, retired := fileFD(h)
			if fd == old || !sameAsPath(t, fd, path) {
				t.Fatal("writeBack did not reopen the descriptor onto the file at the path")
			}
			if len(retired) != 1 || retired[0] != old {
				t.Fatalf("retired %d descriptors, want the old one", len(retired))
			}
			if _, err := old.Stat(); err != nil {
				t.Fatalf("the retired descriptor is not open: %v", err)
			}

			// The last release closes both.
			if err := h.release(); err != nil {
				t.Fatal(err)
			}
			if _, err := old.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("the retired descriptor after the last release: %v", err)
			}
			if _, err := fd.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("the descriptor after the last release: %v", err)
			}
		})
	}
}

// TestWriteBackReusesDescriptor writes an unchanged file back repeatedly and
// checks that it keeps the one descriptor it opened, retiring none.
func TestWriteBackReusesDescriptor(t *testing.T) {
	// Hold a file and write it back, which opens its descriptor.
	path := filepath.Join(t.TempDir(), "same.db")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	table := newFileTable()
	h := table.hold(path)
	h.writeBack(path)
	first, _ := fileFD(h)
	if first == nil {
		t.Fatal("the first writeBack did not open the file")
	}

	// Writing the unchanged file back again reuses the descriptor.
	for range 10 {
		h.writeBack(path)
	}
	fd, retired := fileFD(h)
	if fd != first || len(retired) != 0 {
		t.Fatalf("writeBack reopened an unchanged file: %d retired", len(retired))
	}
	if err := h.release(); err != nil {
		t.Fatal(err)
	}
}

// TestWriteBackSkipsMissingFile removes the held file and checks that
// writeBack neither reopens nor creates a file, and keeps the descriptor for a
// file that returns.
func TestWriteBackSkipsMissingFile(t *testing.T) {
	// Hold a file, write it back, then remove it.
	path := filepath.Join(t.TempDir(), "gone.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	table := newFileTable()
	h := table.hold(path)
	h.writeBack(path)
	first, _ := fileFD(h)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	// A writeBack with no file at the path creates none and retires nothing.
	h.writeBack(path)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writeBack created the file: %v", err)
	}
	if fd, retired := fileFD(h); fd != first || len(retired) != 0 {
		t.Fatal("writeBack replaced the descriptor of a missing file")
	}
	if err := h.release(); err != nil {
		t.Fatal(err)
	}
}

// TestWriteBackConcurrentWithReplacement writes a file back from several
// goroutines while another replaces the file at the path again and again, and
// checks that every descriptor stays valid for its writers, the run is clean
// under the race detector, and the last writeBack names the last file.
func TestWriteBackConcurrentWithReplacement(t *testing.T) {
	// Hold a file shared by the writers.
	path := filepath.Join(t.TempDir(), "race.db")
	if err := os.WriteFile(path, []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	table := newFileTable()
	h := table.hold(path)
	h.writeBack(path)

	// Write back from four goroutines while the file is replaced 50 times.
	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					h.writeBack(path)
				}
			}
		})
	}
	for range 50 {
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("new"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	close(done)
	wg.Wait()

	// Settle on the last file, then release every descriptor.
	h.writeBack(path)
	fd, _ := fileFD(h)
	if !sameAsPath(t, fd, path) {
		t.Fatal("the descriptor does not name the last file at the path")
	}
	if err := h.release(); err != nil {
		t.Fatal(err)
	}
}
