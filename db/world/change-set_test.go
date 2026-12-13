package world

import "testing"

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
