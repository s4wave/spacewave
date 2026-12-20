package os_build_service_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReferencePackageNamesLinux checks the board fixture without requiring its toolchain.
func TestReferencePackageNamesLinux(t *testing.T) {
	// Supply the expected number of packages in descending order with nested metadata.
	var entries []string
	for i := 215; i >= 0; i-- {
		entries = append(entries, fmt.Sprintf(`"pkg-%03d":{"dependencies":["other"]}`, i))
	}
	path := filepath.Join(t.TempDir(), "show-info.json")
	if err := os.WriteFile(path, []byte("{"+strings.Join(entries, ",")+"}"), 0600); err != nil {
		t.Fatal(err)
	}

	// Nested keys must not contribute any package names.
	for i, name := range loadReferenceShowInfoPackages(t, path) {
		if want := fmt.Sprintf("pkg-%03d", i); name != want {
			t.Fatalf("package %d: got %q, want %q", i, name, want)
		}
	}
}
