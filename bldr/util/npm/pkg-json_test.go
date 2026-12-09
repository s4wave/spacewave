package npm

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadPackageVersion checks reading dependency versions from package.json.
func TestLoadPackageVersion(t *testing.T) {
	// Write a self-contained package.json fixture in a temp directory.
	pkgPath := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(pkgPath, []byte(`{"dependencies":{"react":"^19.1.0"},"devDependencies":{"vitest":"4.0.0"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify LoadPackageVersion returns the exact declared version strings.
	ver, err := LoadPackageVersion(pkgPath, "react")
	if err != nil {
		t.Fatal(err)
	}
	if ver != "^19.1.0" {
		t.Fatalf("react version = %q, want ^19.1.0", ver)
	}
	if got, err := LoadPackageVersion(pkgPath, "missing"); err != nil || got != "" {
		t.Fatalf("missing dependency = (%q, %v), want (\"\", nil)", got, err)
	}
}
