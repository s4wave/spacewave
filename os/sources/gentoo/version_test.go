package os_sources_gentoo

import (
	"bytes"
	"testing"
)

// TestCompareVersionFollowsPMS checks version ordering against PMS section 3.3.
func TestCompareVersionFollowsPMS(t *testing.T) {
	for _, tc := range []struct{ older, newer string }{
		{"1.0_rc9", "1.0_rc10"},
		{"1.0_p9", "1.0_p20240101"},
		{"1.0_alpha2", "1.0_beta1"},
		{"1.0_rc1", "1.0_rc1_p1"},
		{"1.0_rc1_pre2", "1.0_rc1"},
		{"1.0_rc1_p1", "1.0"},
		{"1.0", "1.0_p"},
		{"9e", "10"},
		{"1.0.2", "1.0.2u"},
		{"1.0.2k", "1.0.2u"},
		{"1", "1.0"},
		{"1.05", "1.1"},
		{"1.9", "1.10"},
		{"1.0-r9", "1.0-r10"},
	} {
		if CompareVersion(tc.older, tc.newer) >= 0 || CompareVersion(tc.newer, tc.older) <= 0 {
			t.Errorf("want %q older than %q, got %d and %d", tc.older, tc.newer, CompareVersion(tc.older, tc.newer), CompareVersion(tc.newer, tc.older))
		}
	}
	if got := CompareVersion("1.0_rc", "1.0_rc0"); got != 0 {
		t.Errorf("a missing suffix number compared as %d, want 0", got)
	}
}

// TestParseManifestKeepsLinesAfterALongOne requires an entry longer than a
// scanner's default buffer to hide nothing after it.
func TestParseManifestKeepsLinesAfterALongOne(t *testing.T) {
	raw := bytes.Repeat([]byte("x"), 70*1024)
	raw = append(raw, "\nDIST busybox.tar.bz2 12 SHA512 ABCD\n"...)
	if got := ParseManifest(raw)["busybox.tar.bz2"]; got.Size != 12 || got.SHA512 != "abcd" {
		t.Fatalf("entry after a long line = %+v", got)
	}
}
