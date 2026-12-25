package world

import (
	"fmt"
	"testing"
)

// BenchmarkMergeChangeSets folds one small revision after another into the
// changes a slow watcher has not taken yet, as a change feed does per revision,
// and takes the union.
func BenchmarkMergeChangeSets(b *testing.B) {
	for _, revisions := range []int{1, 2, 64, 512} {
		b.Run(fmt.Sprintf("revisions=%d", revisions), func(b *testing.B) {
			// Change four keys per revision, spread over the key space.
			changes := make([]*ChangeSet, revisions)
			for i := range changes {
				cs := &ChangeSet{}
				for j := range 4 {
					cs.Keys = append(cs.Keys, fmt.Sprintf("object/%d/%06d", j, i*7919%revisions))
				}
				changes[i] = cs
			}

			// Fold them all.
			b.ReportAllocs()
			for b.Loop() {
				merger := NewChangeMerger(4096, UnknownWatcherLag)
				for _, cs := range changes {
					merger.Add(cs)
				}
				if merged := merger.Changes(); len(merged.Keys) != 4*revisions {
					b.Fatalf("merged %d keys, want %d", len(merged.Keys), 4*revisions)
				}
			}
		})
	}
}
