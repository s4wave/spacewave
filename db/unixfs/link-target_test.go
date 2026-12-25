package unixfs

import (
	"slices"
	"testing"
)

// TestSplitLinkTarget checks that a link target survives storage and that no
// stored component is empty.
func TestSplitLinkTarget(t *testing.T) {
	for _, target := range []string{"a", "a/b", "../a", "./a", "a/../b", "dir/", "a//b///", "//a", ".", "..", "/a/b", "/a/", "//", "///a//"} {
		parts, isAbsolute := SplitLinkTarget(target)
		if len(parts) == 0 || slices.Contains(parts, "") {
			t.Fatalf("%q has an empty component: %q", target, parts)
		}
		if got := JoinLinkTarget(parts, isAbsolute); got != target {
			t.Fatalf("%q became %q", target, got)
		}
	}
}
