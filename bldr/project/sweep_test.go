package bldr_project

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadExtendedProjectConfigRejectsTraversal verifies modulePath cannot
// escape sourcePath/vendor via relative traversal or absolute paths.
func TestLoadExtendedProjectConfigRejectsTraversal(t *testing.T) {
	// Place a valid bldr.yaml outside vendor/ where a traversal would find it.
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "bldr.yaml"), []byte("id: leaked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bldr.yaml"), []byte("id: root\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Each escaping module path must be rejected before reading.
	for _, bad := range []string{"../outside", "..", ".", "/etc"} {
		if conf, _, err := LoadExtendedProjectConfig(root, bad); err == nil {
			t.Fatalf("LoadExtendedProjectConfig(%q) unexpectedly succeeded: %+v", bad, conf)
		}
	}
}
