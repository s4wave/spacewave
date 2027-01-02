//go:build !js

package devtool_store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestOpenVolumeFilePreservesNonNotExistError verifies non-ENOENT stat errors
// (such as ENOTDIR when a parent path component is a regular file) are not
// rewritten as "devtool database not found".
func TestOpenVolumeFilePreservesNonNotExistError(t *testing.T) {
	dir := t.TempDir()
	parentFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(parentFile, "devtool.s4wave")

	_, err := OpenVolumeFile(t.Context(), logrus.NewEntry(logrus.New()), badPath, false)
	if err == nil {
		t.Fatal("expected error for path beneath a regular file")
	}
	if strings.Contains(err.Error(), "not found") {
		t.Fatalf("non-ENOENT error was masked as not found: %v", err)
	}
}
