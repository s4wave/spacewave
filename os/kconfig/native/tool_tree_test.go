package os_kconfig_native

import (
	"crypto/sha256"
	"fmt"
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

// TestPreparedKernelTree checks exact archive and Makefile identity.
func TestPreparedKernelTree(t *testing.T) {
	// Set up one trusted tool image and a minimal source tree.
	root := t.TempDir()
	tool := filepath.Join(root, "buildroot")
	archive := filepath.Join(root, "linux.tar.xz")
	data := []byte("pinned")
	dir := filepath.Join(root, "linux-src", fmt.Sprintf("%x", sha256.Sum256(data)))
	if err := os.MkdirAll(filepath.Join(dir, "scripts", "kconfig"), 0755); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{archive: string(data), filepath.Join(dir, "Kconfig"): "", filepath.Join(dir, "Makefile"): "VERSION = 7\nPATCHLEVEL = 3\nSUBLEVEL = 9\n"} {
		if err := os.WriteFile(file, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Reject both version drift and an archive replaced under the same filename.
	if preparedLinuxTree(tool, archive, "7.3.9") != dir || preparedLinuxTree(tool, archive, "7.3.8") != "" {
		t.Fatal("version mismatch")
	}
	if err := os.WriteFile(archive, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if preparedLinuxTree(tool, archive, "7.3.9") != "" {
		t.Fatal("stale extraction")
	}
}

// TestKernelPlanInputPaths keeps Forge paths in the saved config.
func TestKernelPlanInputPaths(t *testing.T) {
	// Only the isolated printvars query should reference the evaluator mount.
	original := "BR2_GLOBAL_PATCH_DIR=\"/tmp/in/skiffos/base /tmp/in/skiffos/board\"\nBR2_OTHER=\"/tmp/in/skiffos/file\"\n"
	in := []byte(original)
	got := string(kernelPlanConfig(in, "/tmp/kconfig/src"))
	if got != "BR2_GLOBAL_PATCH_DIR=\"/tmp/kconfig/src/base /tmp/kconfig/src/board\"\nBR2_OTHER=\"/tmp/in/skiffos/file\"\n" || string(in) != original || string(kernelPlanConfig(in, "/host")) != original {
		t.Fatal(got)
	}
}
