package os_sources_arch

import (
	"bytes"
	"testing"
)

// TestCompareVersionFollowsVercmp checks cases from pacman's vercmp test suite.
func TestCompareVersionFollowsVercmp(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.5.0", "1.5.0", 0},
		{"1.5.1", "1.5.0", 1},
		{"1.5.1", "1.5", 1},
		{"1.5b-1", "1.5-1", -1},
		{"1.5b", "1.5", -1},
		{"1.5b", "1.5.1", -1},
		{"1.0a", "1.0alpha", -1},
		{"1.0alpha", "1.0b", -1},
		{"1.0beta", "1.0rc", -1},
		{"1.0rc", "1.0", -1},
		{"1.0rc1-1", "1.0-1", -1},
		{"1.5.a", "1.5", 1},
		{"1.5.b", "1.5.1", -1},
		{"2.0", "2_0", 0},
		{"2.0.a", "2_0.a", 0},
		{"2..0", "2.0", 1},
		{"2.38-7", "2.38", 0},
		{"2.38-7", "2.38-10", -1},
		{"0:1.0", "1:1.0", -1},
		{"1:1.0", "2.0", 1},
	} {
		if got := CompareVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersion(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
		if got := CompareVersion(tc.b, tc.a); got != -tc.want {
			t.Errorf("CompareVersion(%q, %q) = %d, want %d", tc.b, tc.a, got, -tc.want)
		}
	}
}

// TestParsePkgInfoKeepsLinesAfterALongOne requires a field longer than a
// scanner's default buffer to hide nothing after it.
func TestParsePkgInfoKeepsLinesAfterALongOne(t *testing.T) {
	raw := append([]byte("pkgdesc = "), bytes.Repeat([]byte("x"), 70*1024)...)
	raw = append(raw, "\ndepend = glibc\n"...)
	info := make(map[string][]string)
	parsePkgInfo(raw, info)
	if got := info["depend"]; len(got) != 1 || got[0] != "glibc" {
		t.Fatalf("depend = %q, want glibc", got)
	}
}
