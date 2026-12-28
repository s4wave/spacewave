package merge

import (
	"cmp"
	"slices"
)

// MergeAndSortSlices merges the slices and sorts them iif dirty.
func MergeAndSortSlices[S ~[]E, E cmp.Ordered](mergeTo *S, mergeFrom S) {
	// Index existing values once before appending unseen entries.
	var dirty bool
	dest := *mergeTo
	seen := make(map[E]struct{}, len(dest))
	for _, value := range dest {
		seen[value] = struct{}{}
	}
	for _, value := range mergeFrom {
		var zero E
		if value == zero {
			continue
		}
		if _, ok := seen[value]; !ok {
			seen[value] = struct{}{}
			dirty = true
			dest = append(dest, value)
		}
	}
	if dirty {
		slices.Sort(dest)
		*mergeTo = dest
	}
}
