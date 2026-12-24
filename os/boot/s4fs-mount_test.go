//go:build linux

package boot

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-billy/v6/osfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// TestS4FSPartialWriteKeepsFile verifies that a write covering part of a page
// the kernel has not read keeps the rest of the file, both in the mount and in
// the stored file. It needs root and the s4fs kernel module.
func TestS4FSPartialWriteKeepsFile(t *testing.T) {
	// Skip where this process cannot mount s4fs.
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		t.Skip(err)
	}
	if os.Geteuid() != 0 {
		t.Skip("mounting s4fs requires root")
	}

	// Store files the kernel has never read.
	stored, target := t.TempDir(), t.TempDir()
	want := make([]byte, 3*os.Getpagesize()+100)
	for i := range want {
		want[i] = byte('a' + i%26)
	}
	for _, name := range []string{"append", "patch"} {
		if err := os.WriteFile(filepath.Join(stored, name), want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mnt, err := MountS4FS(t.Context(), "/dev/s4fs", target, unixfs_billy.NewBillyFSCursor(osfs.New(stored), ""), 4, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mnt.Close() })

	// Append to one file and overwrite bytes across a page boundary in another.
	patch := []byte("PATCH")
	patchAt := os.Getpagesize() - 2
	writes := []struct {
		// name is the file written.
		name string
		// flag opens it for the write.
		flag int
		// at is the write's offset, or the file's end when it appends.
		at int
		// want is the file's content afterwards.
		want []byte
	}{
		{"append", os.O_WRONLY | os.O_APPEND, len(want), append(bytes.Clone(want), patch...)},
		{"patch", os.O_WRONLY, patchAt, append(append(bytes.Clone(want[:patchAt]), patch...), want[patchAt+len(patch):]...)},
	}
	for _, w := range writes {
		// Write without reading the file first.
		f, err := os.OpenFile(filepath.Join(target, w.name), w.flag, 0)
		if err != nil {
			t.Fatal(err)
		}
		if w.flag&os.O_APPEND != 0 {
			_, err = f.Write(patch)
		} else {
			_, err = f.WriteAt(patch, int64(w.at))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		// Compare the mounted and the stored file.
		for _, dir := range []string{target, stored} {
			got, err := os.ReadFile(filepath.Join(dir, w.name))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, w.want) {
				at := 0
				for at < min(len(got), len(w.want)) && got[at] == w.want[at] {
					at++
				}
				t.Fatalf("%s in %s: %d bytes, want %d; first difference at %d", w.name, dir, len(got), len(w.want), at)
			}
		}
	}
}
