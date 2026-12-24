//go:build linux

package os_mounthelper

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestEnsurePath checks that the helper is found after EnsurePath, and that PATH
// never gains an empty entry, which would mean the current directory.
func TestEnsurePath(t *testing.T) {
	for name, path := range map[string]string{"empty": "", "set": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			// Start without an installed helper.
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("PATH", path)
			if err := EnsurePath(); err != nil {
				t.Fatal(err)
			}

			// Find the linked helper, after what PATH held before.
			entries := filepath.SplitList(os.Getenv("PATH"))
			if slices.Contains(entries, "") || (path != "" && entries[0] != path) {
				t.Fatalf("PATH = %q", entries)
			}
			if _, err := exec.LookPath(Name); err != nil {
				t.Fatal(err)
			}
		})
	}
}
