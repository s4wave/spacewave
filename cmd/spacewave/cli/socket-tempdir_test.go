//go:build !js

package spacewave_cli

import (
	"os"
	"testing"
)

// shortSocketTempDir returns a fresh directory under /tmp whose paths stay
// well under the Unix socket path limit, whatever TMPDIR and the test name
// are. It falls back to t.TempDir when /tmp is unavailable, and removes the
// directory when the test ends.
func shortSocketTempDir(t *testing.T) string {
	// Create the directory under /tmp, keeping t.TempDir as the fallback.
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sw-")
	if err != nil {
		return t.TempDir()
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
