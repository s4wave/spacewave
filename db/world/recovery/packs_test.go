//go:build !js && !wasip1

package world_recovery

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// makePackDir creates n empty files in a new directory and returns it with
// their names in order.
func makePackDir(tb testing.TB, n int) (string, []string) {
	// Create the files in an order unlike their names'.
	tb.Helper()
	dir := tb.TempDir()
	names := make([]string, n)
	for i := range n {
		names[i] = fmt.Sprintf("%08d.kvf", (i*7919)%n)
		if err := os.WriteFile(filepath.Join(dir, names[i]), nil, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	slices.Sort(names)
	return dir, names
}

// TestNextPackNames lists a directory in passes of a few names, and checks
// that the passes give every file once and in order and report the link.
func TestNextPackNames(t *testing.T) {
	// Put a link between the files.
	dir, want := makePackDir(t, 101)
	if err := os.Symlink(filepath.Join(dir, want[0]), filepath.Join(dir, "00000050.link")); err != nil {
		t.Fatal(err)
	}

	// List with limits below, at and above the number of files.
	for _, limit := range []int{1, 7, 100, 101, 1000} {
		var got []string
		after, skipped := "", false
		for {
			names, err := nextPackNames(dir, PackTier_PACK_TIER_REMOTE, after, limit, func() { skipped = true })
			if err != nil {
				t.Fatal(err)
			}
			if len(names) == 0 {
				break
			}
			if len(names) > limit {
				t.Fatalf("limit %d returned %d names", limit, len(names))
			}
			got = append(got, names...)
			after = names[len(names)-1]
		}
		if !slices.Equal(got, want) || !skipped {
			t.Fatalf("limit %d: listed %d files, skipped %v, want %d and the link", limit, len(got), skipped, len(want))
		}
	}
}

// BenchmarkPackNames lists the packs of a directory of n as a scan does.
func BenchmarkPackNames(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			dir, want := makePackDir(b, n)
			for b.Loop() {
				if got := listPackNames(b, dir); got != len(want) {
					b.Fatalf("listed %d names, want %d", got, len(want))
				}
			}
		})
	}
}

// listPackNames returns the number of packs in dir, found as a scan finds them.
func listPackNames(tb testing.TB, dir string) int {
	count, after := 0, ""
	for {
		names, err := nextPackNames(dir, PackTier_PACK_TIER_REMOTE, after, packNameBatch, func() {})
		if err != nil {
			tb.Fatal(err)
		}
		if len(names) == 0 {
			return count
		}
		count += len(names)
		after = names[len(names)-1]
	}
}
