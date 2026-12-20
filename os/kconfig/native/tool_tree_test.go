package os_kconfig_native

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDetachedToolTree prevents a sandbox fallback from masking an incomplete checkout.
func TestDetachedToolTree(t *testing.T) {
	// Model a layers-only input and a separate, read-only Buildroot tool tree.
	root, tool := t.TempDir(), t.TempDir()
	populate := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "support", "kconfig"), 0755); err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{"Config.in", "support/kconfig/Makefile"} {
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	populate(tool)
	if got, err := locateBuildrootDir(root, tool); err != nil || got != tool {
		t.Fatalf("detached: %q %v", got, err)
	}
	nested := filepath.Join(root, "buildroot")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := locateBuildrootDir(root, tool); err == nil {
		t.Fatal("masked incomplete checkout")
	}
	populate(nested)
	if got, err := locateBuildrootDir(root, tool); err != nil || got != nested {
		t.Fatalf("embedded: %q %v", got, err)
	}
}
