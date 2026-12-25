package space_migration

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestRenamedParent expands renamed parents over nested, sibling and
// empty-segment keys, and checks each expansion against the longest renamed key
// that is a path prefix of it.
func TestRenamedParent(t *testing.T) {
	// Rename a parent, one of its children and a key with an empty segment.
	renames := map[string]string{"a": "a~x", "a/b/c": "a/b/c~x", "e/": "e/~x", "": "~x"}
	keys := []string{"", "/z", "a", "a-b", "a/b", "a/b/c", "a/b/c/d", "a/b/cc", "a/b/e/f", "ab/c", "e", "e/", "e//f", "e/f", "g/h"}
	mapped := make(map[string]string, len(keys))
	for _, key := range keys {
		mapped[key] = key
	}
	maps.Copy(mapped, renames)

	// Expand every key in order, as the planner does.
	slices.Sort(keys)
	for _, key := range keys {
		if mapped[key] != key {
			continue
		}

		// Find the longest renamed parent by testing every key.
		var wantSource, wantDestination string
		for _, parent := range keys {
			if mapped[parent] != parent && strings.HasPrefix(key, parent+"/") && len(parent) > len(wantSource) {
				wantSource, wantDestination = parent, mapped[parent]
			}
		}
		source, destination := renamedParent(mapped, key)
		if source != wantSource || destination != wantDestination {
			t.Fatalf("%q: parent %q renamed %q, want %q renamed %q", key, source, destination, wantSource, wantDestination)
		}
		if source != "" {
			mapped[key] = destination + key[len(source):]
		}
	}

	// The nearest rename wins, and a sibling prefix is no parent.
	want := map[string]string{"a/b": "a~x/b", "a/b/c/d": "a/b/c~x/d", "a/b/cc": "a~x/b/cc", "a/b/e/f": "a~x/b/e/f", "a-b": "a-b", "ab/c": "ab/c", "e//f": "e/~x/f", "e/f": "e/f", "/z": "/z"}
	for key, destination := range want {
		if mapped[key] != destination {
			t.Errorf("%q mapped to %q, want %q", key, mapped[key], destination)
		}
	}
}
