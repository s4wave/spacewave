package world

import (
	"strconv"
	"testing"
)

// BenchmarkReadSetTouchedPatterns tests a large change against a view that
// looked up the relationships of many objects, none of which changed.
// ReadSet.Touched memoizes one ChangeSet, so the benchmark alternates two.
func BenchmarkReadSetTouchedPatterns(b *testing.B) {
	for _, patterns := range []int{1, 16, 256, 4096} {
		b.Run("patterns="+strconv.Itoa(patterns), func(b *testing.B) {
			// Look up the typed relationships of every object.
			set := NewReadSet()
			for i := range patterns {
				set.addPatterns(NewGraphQuadWithKeys("read/"+strconv.Itoa(i), "<rel>", "", ""))
			}

			// Change relationships of other objects.
			var changes [2]*ChangeSet
			for i := range changes {
				changes[i] = &ChangeSet{}
				for j := range 1024 {
					key := strconv.Itoa(i) + "/" + strconv.Itoa(j)
					changes[i].Quads = append(changes[i].Quads, NewGraphQuadWithKeys("other/"+key, "<rel>", "target/"+key, ""))
				}
			}

			// Test each change in turn.
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if set.Touched(changes[i%2]) {
					b.Fatal("an unrelated change touched the view")
				}
			}
		})
	}
}

// BenchmarkReadSetAddPatterns records lookups as a view does while it
// evaluates, which happens far more often than a change is tested.
func BenchmarkReadSetAddPatterns(b *testing.B) {
	// Prepare the lookups of one view.
	filters := make([]GraphQuad, 64)
	for i := range filters {
		filters[i] = NewGraphQuadWithKeys("read/"+strconv.Itoa(i), "<rel>", "", "")
	}

	// Record them one at a time in a fresh set.
	b.ReportAllocs()
	for b.Loop() {
		set := NewReadSet()
		for _, filter := range filters {
			set.addPatterns(filter)
		}
	}
}
