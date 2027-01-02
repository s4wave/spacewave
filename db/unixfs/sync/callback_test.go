package unixfs_sync

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
)

// TestFilterFileList checks sorted and unsorted lists accept the same paths.
func TestFilterFileList(t *testing.T) {
	// Filter one list in either order.
	for _, test := range []struct {
		paths  []string
		sorted bool
	}{{[]string{"a", "b/c", "z"}, true}, {[]string{"z", "a", "b/c"}, false}} {
		filter := NewFilterFileList(test.paths, test.sorted)
		for path, want := range map[string]bool{"a": true, "b/c": true, "z": true, "b": false, "": false} {
			if got, err := filter(t.Context(), path, unixfs.NewFSCursorNodeType_File()); err != nil || got != want {
				t.Errorf("sorted=%v %q = %v, %v, want %v", test.sorted, path, got, err, want)
			}
		}
	}
}

// BenchmarkFilterUnsortedList measures filtering every file of a tree against
// an unsorted list of its files.
func BenchmarkFilterUnsortedList(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run("files="+strconv.Itoa(count), func(b *testing.B) {
			// List the files newest first.
			paths := make([]string, count)
			for i := range paths {
				paths[i] = "dir/file-" + strconv.Itoa(count-i)
			}

			// Filter each of them.
			for b.Loop() {
				filter := NewFilterFileList(paths, false)
				for _, path := range paths {
					if ok, err := filter(b.Context(), path, unixfs.NewFSCursorNodeType_File()); err != nil || !ok {
						b.Fatal(path, ok, err)
					}
				}
			}
		})
	}
}
