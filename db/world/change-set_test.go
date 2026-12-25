package world

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// TestMergeChangeSetsCause checks that a union keeps the cause of the first
// unknown input and names the caller's overflow cause when it outgrows its
// bound.
func TestMergeChangeSetsCause(t *testing.T) {
	// An unknown input keeps its own cause, whichever side it is on.
	known := &ChangeSet{Keys: []string{"a"}}
	gap := NewUnknownChangeSet(UnknownNoticeGap)
	if got := MergeChangeSets(known, gap, 8, UnknownWatcherLag); got.Cause != UnknownNoticeGap {
		t.Fatalf("merge with an unknown second input has cause %q", got.Cause)
	}
	if got := MergeChangeSets(gap, NewUnknownChangeSet(UnknownBulkChange), 8, UnknownWatcherLag); got.Cause != UnknownNoticeGap {
		t.Fatalf("merge of two unknown inputs has cause %q", got.Cause)
	}

	// A union past the bound names the caller's overflow cause.
	other := &ChangeSet{Keys: []string{"b"}}
	got := MergeChangeSets(known, other, 1, UnknownWatcherLag)
	if !got.Unknown || got.Cause != UnknownWatcherLag {
		t.Fatalf("overflowing merge = %+v, want unknown from watcher lag", got)
	}

	// A union within the bound stays known.
	if got := MergeChangeSets(known, other, 2, UnknownWatcherLag); got.Unknown || len(got.Keys) != 2 {
		t.Fatalf("bounded merge = %+v, want two keys", got)
	}
}

// TestChangeMergerMatchesPairwiseUnion checks that folding random ChangeSets
// through one ChangeMerger lists what joining and sorting them pair by pair
// does at every step, and that neither an input nor an earlier result changes.
func TestChangeMergerMatchesPairwiseUnion(t *testing.T) {
	// Join two ChangeSets by the contract's definition.
	const limit = 40
	union := func(a, b *ChangeSet) *ChangeSet {
		if a == nil || b.Unknown && !a.Unknown {
			return b
		}
		if a.Unknown {
			return a
		}
		keys := slices.Concat(a.Keys, b.Keys)
		slices.Sort(keys)
		keys = slices.Compact(keys)
		quads := slices.Concat(a.Quads, b.Quads)
		if len(keys)+len(quads) > limit {
			return NewUnknownChangeSet(UnknownMergeLimit)
		}
		return &ChangeSet{Keys: keys, Quads: quads}
	}
	same := func(a, b *ChangeSet) bool {
		return a.Unknown == b.Unknown && a.Cause == b.Cause && slices.Equal(a.Keys, b.Keys) && slices.Equal(a.Quads, b.Quads)
	}

	// Fold runs of random ChangeSets, now and then an unknown one.
	rng := rand.New(rand.NewPCG(5, 6))
	for range 500 {
		merger := NewChangeMerger(limit, UnknownMergeLimit)
		if !merger.Empty() || merger.Changes() != nil {
			t.Fatal("a new merger holds changes")
		}
		if merger.Add(nil); !merger.Empty() {
			t.Fatal("a nil ChangeSet added changes")
		}
		var want, got, copied *ChangeSet
		for range 1 + rng.IntN(12) {
			next := &ChangeSet{}
			if rng.IntN(40) == 0 {
				next = NewUnknownChangeSet(UnknownNoticeGap)
			} else {
				for range rng.IntN(5) {
					next.Keys = append(next.Keys, strconv.Itoa(rng.IntN(30)))
				}
				for range rng.IntN(3) {
					next.Quads = append(next.Quads, NewGraphQuad(strconv.Itoa(rng.IntN(30)), "p", "o", ""))
				}
			}
			input := &ChangeSet{Unknown: next.Unknown, Cause: next.Cause, Keys: slices.Clone(next.Keys), Quads: slices.Clone(next.Quads)}
			merger.Add(next)
			if !same(next, input) {
				t.Fatalf("adding %+v changed it to %+v", input, next)
			}

			// The result before this Add still reads as it did.
			if got != nil && !same(got, copied) {
				t.Fatalf("a later Add changed a result from %+v to %+v", copied, got)
			}
			want, got = union(want, next), merger.Changes()
			copied = &ChangeSet{Unknown: got.Unknown, Cause: got.Cause, Keys: slices.Clone(got.Keys), Quads: slices.Clone(got.Quads)}
			if !same(got, want) || merger.Unknown() != want.Unknown || merger.Empty() {
				t.Fatalf("merged %+v, want %+v", got, want)
			}
		}
	}
}
