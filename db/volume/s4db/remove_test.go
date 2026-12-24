//go:build !js && !wasip1

package volume_s4db

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/s4db"
)

// writeFiles creates the named files in dir with content, which starts a claim
// so that a marker file reads as one.
func writeFiles(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(claimHeader+" source\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// dirNames returns the sorted names in dir.
func dirNames(t *testing.T, dir string) []string {
	// List the directory, which ReadDir sorts.
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// TestRemoveWaitsForClose checks that Remove keeps a Volume that this process
// has open and removes it once it closes.
func TestRemoveWaitsForClose(t *testing.T) {
	// Open a database beside a kept copy of its previous file.
	dir := t.TempDir()
	path := filepath.Join(dir, "vol")
	db, err := s4db.Open(path, s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, "vol"+preRewriteSuffix)

	// A wait that ends early removes nothing.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := Remove(ctx, path); ctx.Err() == nil || !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("remove of an open volume = %v before the deadline", err)
	}
	if got := dirNames(t, dir); len(got) != 2 {
		t.Fatalf("files %v after the refused remove", got)
	}

	// Close the database during the next remove.
	removed := make(chan error, 1)
	go func() { removed <- Remove(t.Context(), path) }()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if got := dirNames(t, dir); len(got) != 0 {
		t.Fatalf("files %v after the remove", got)
	}
}

// TestRemoveBeside checks which files beside the Volume file Remove deletes,
// with and without the Volume file itself.
func TestRemoveBeside(t *testing.T) {
	// A conversion's files belong to the Volume, and an unclaimed file does not.
	pre, tmp, marker := "vol"+preRewriteSuffix, "vol"+convertingSuffix, "vol"+convertedMarkerSuffix
	for _, tc := range []struct {
		name   string
		volume bool
		files  []string
		keep   []string
	}{
		{"conversion files", true, []string{pre, tmp, marker, "vol-lock", "vol-lock-coord"}, nil},
		{"volume file already gone", false, []string{pre, tmp, marker}, nil},
		{"unclaimed file", true, []string{pre, tmp}, []string{tmp}},
		{"another volume", true, []string{pre, "vol2", "vol2" + preRewriteSuffix}, []string{"vol2", "vol2" + preRewriteSuffix}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Lay out the files.
			dir := t.TempDir()
			path := filepath.Join(dir, "vol")
			if tc.volume {
				db, err := s4db.Open(path, s4db.Options{})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
			writeFiles(t, dir, tc.files...)

			// Remove the Volume and compare what is left.
			err := Remove(t.Context(), path)
			if tc.volume && err != nil || !tc.volume && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("remove = %v with volume file %v", err, tc.volume)
			}
			if got := dirNames(t, dir); !slices.Equal(got, tc.keep) {
				t.Fatalf("files %v, want %v", got, tc.keep)
			}
		})
	}
}

// TestRemoveLink checks that Remove deletes the file a symbolic link names, with
// the files beside it, and the link.
func TestRemoveLink(t *testing.T) {
	// Link to a database in another directory.
	dir, linkDir := t.TempDir(), t.TempDir()
	path, link := filepath.Join(dir, "vol"), filepath.Join(linkDir, "vol")
	db, err := s4db.Open(path, s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, "vol"+preRewriteSuffix)
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}

	// Remove through the link.
	if err := Remove(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	if got := append(dirNames(t, dir), dirNames(t, linkDir)...); len(got) != 0 {
		t.Fatalf("files %v after the remove", got)
	}

	// Remove a link that a crash left without its file.
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := Remove(t.Context(), link); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("remove of a link without a file = %v", err)
	}
	if got := dirNames(t, linkDir); len(got) != 0 {
		t.Fatalf("files %v after the second remove", got)
	}
}
