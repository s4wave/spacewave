//go:build !js

package storage_native

import "testing"

// TestVolumeFileRejectsEmptyAndNul verifies volumeFile rejects empty IDs and
// NUL bytes instead of returning a hidden ".s4wave" or invalid path.
func TestVolumeFileRejectsEmptyAndNul(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"", "bad\x00id"} {
		if got, err := volumeFile(root, bad, ".s4wave"); err == nil {
			t.Fatalf("volumeFile(%q) unexpectedly succeeded: %s", bad, got)
		}
	}
}
