package launcher_install

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFormatProductVersion checks the version Settings > Apps shows for the
// fixed product version a release stamps into the launcher.
func TestFormatProductVersion(t *testing.T) {
	// Pair each fixed version with the text the release wrote.
	cases := []struct {
		ms, ls uint32
		want   string
		ok     bool
	}{
		{ms: 0<<16 | 57, ls: 32 << 16, want: "0.57.32", ok: true},
		{ms: 1<<16 | 2, ls: 3<<16 | 4, want: "1.2.3.4", ok: true},
		{ms: 2 << 16, ls: 0, want: "2.0.0", ok: true},
		{ms: 0, ls: 0, want: "", ok: false},
	}

	// Format each version and compare it with the expected text.
	for _, tc := range cases {
		got, ok := formatProductVersion(tc.ms, tc.ls)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("formatProductVersion(%#x, %#x) = %q, %v; want %q, %v", tc.ms, tc.ls, got, ok, tc.want, tc.ok)
		}
	}
}

// TestInstallSizeKB checks that the install size rounds up to whole kilobytes
// and counts an absent file as empty.
func TestInstallSizeKB(t *testing.T) {
	// Write a launcher of one kilobyte and one byte beside a missing helper.
	dir := t.TempDir()
	launcher := filepath.Join(dir, "Spacewave.exe")
	if err := os.WriteFile(launcher, make([]byte, 1025), 0o600); err != nil {
		t.Fatal(err)
	}

	// The size rounds up, and the missing helper adds nothing.
	if got := installSizeKB(launcher, filepath.Join(dir, "spacewave-helper.exe")); got != 2 {
		t.Fatalf("installSizeKB = %d, want 2", got)
	}
}
