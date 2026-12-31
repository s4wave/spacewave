package world_control

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/hash"
)

// scriptedFeedWorld reports a scripted change feed through WatchChanges. Its
// other WorldState methods are unset and must not be called.
type scriptedFeedWorld struct {
	world.WorldState
	// steps are the revisions the feed reports after the watch's afterSeqno,
	// in order.
	steps []scriptedStep
	// afterSeqno records the seqno the last watch started after.
	afterSeqno uint64
	// stall makes the feed wait for the context to end after its steps.
	stall bool
}

// scriptedStep is one revision of a scriptedFeedWorld.
type scriptedStep struct {
	// seqno is the revision.
	seqno uint64
	// changes are its changes.
	changes *world.ChangeSet
}

// WatchChanges implements world.ChangeWatcher.
func (s *scriptedFeedWorld) WatchChanges(
	ctx context.Context,
	afterSeqno uint64,
	_ world.ChangeFilter,
	cb func(seqno uint64, changes *world.ChangeSet) error,
) error {
	// Report each scripted revision, then wait out a stalled feed.
	s.afterSeqno = afterSeqno
	for _, step := range s.steps {
		if err := cb(step.seqno, step.changes); err != nil {
			return err
		}
	}
	if s.stall {
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("feed ended")
}

// TestWatchLoopSinceChangesThrough verifies how the loop merges the change feed
// and when it reports the changes as unknown.
func TestWatchLoopSinceChangesThrough(t *testing.T) {
	// Build quads and known change sets for the scripted revisions.
	quadAt := func(subject string) world.GraphQuad {
		return world.NewGraphQuadWithKeys(subject, "p", "o", "")
	}
	known := func(keys ...string) *world.ChangeSet { return &world.ChangeSet{Keys: keys} }

	// Script a feed for each case, and the changes the loop reports.
	tests := []struct {
		name  string
		since watchLoopSince
		feed  *scriptedFeedWorld
		to    uint64
		// wantNil expects unknown changes.
		wantNil bool
		// wantKeys are the merged keys when known.
		wantKeys []string
	}{
		{name: "no previous run", since: watchLoopSince{}, feed: &scriptedFeedWorld{}, to: 5, wantNil: true},
		{name: "run that failed", since: watchLoopSince{seqno: 3}, feed: &scriptedFeedWorld{}, to: 5, wantNil: true},
		{name: "world replaced by a lower seqno", since: watchLoopSince{seqno: 9, ok: true}, feed: &scriptedFeedWorld{}, to: 5, wantNil: true},
		{name: "world replaced at the same seqno", since: watchLoopSince{seqno: 5, root: &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3}}, ok: true}, feed: &scriptedFeedWorld{}, to: 5, wantNil: true},
		{name: "world has not moved", since: watchLoopSince{seqno: 5, ok: true}, feed: &scriptedFeedWorld{}, to: 5},
		{
			name:  "merges the revisions through the seqno",
			since: watchLoopSince{seqno: 3, ok: true},
			feed: &scriptedFeedWorld{steps: []scriptedStep{
				{seqno: 4, changes: known("a")},
				{seqno: 5, changes: known("b", "a")},
				{seqno: 6, changes: known("never")},
			}},
			to:       5,
			wantKeys: []string{"a", "b"},
		},
		{
			name:     "a revision past the seqno is included",
			since:    watchLoopSince{seqno: 3, ok: true},
			feed:     &scriptedFeedWorld{steps: []scriptedStep{{seqno: 7, changes: known("late")}}},
			to:       5,
			wantKeys: []string{"late"},
		},
		{
			name:    "an unknown revision",
			since:   watchLoopSince{seqno: 3, ok: true},
			feed:    &scriptedFeedWorld{steps: []scriptedStep{{seqno: 4, changes: known("a")}, {seqno: 5, changes: world.NewUnknownChangeSet(world.UnknownCatchUpGap)}}},
			to:      9,
			wantNil: true,
		},
		{
			name:    "no change feed",
			since:   watchLoopSince{seqno: 3, ok: true},
			feed:    &scriptedFeedWorld{steps: []scriptedStep{{seqno: 4, changes: world.NewUnknownChangeSet(world.UnknownNoFeed)}}},
			to:      4,
			wantNil: true,
		},
		{
			name:  "more changes than the merge limit",
			since: watchLoopSince{seqno: 3, ok: true},
			feed: &scriptedFeedWorld{steps: []scriptedStep{
				{seqno: 4, changes: &world.ChangeSet{Quads: manyQuads(quadAt, changesMergeLimit)}},
				{seqno: 5, changes: &world.ChangeSet{Quads: manyQuads(quadAt, 2)}},
			}},
			to:      9,
			wantNil: true,
		},
		{
			name:    "a feed that ends before the seqno",
			since:   watchLoopSince{seqno: 3, ok: true},
			feed:    &scriptedFeedWorld{steps: []scriptedStep{{seqno: 4, changes: known("a")}}},
			to:      9,
			wantNil: true,
		},
	}

	// Run each case.
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Merge the scripted feed.
			got := tt.since.changesThrough(t.Context(), tt.feed, tt.to, nil)

			// Check unknown, empty or merged changes.
			if tt.wantNil {
				if got != nil {
					t.Fatalf("changes = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.Unknown {
				t.Fatalf("changes = %+v, want known", got)
			}
			if len(got.Keys) != len(tt.wantKeys) {
				t.Fatalf("keys = %v, want %v", got.Keys, tt.wantKeys)
			}
			for i := range tt.wantKeys {
				if got.Keys[i] != tt.wantKeys[i] {
					t.Fatalf("keys = %v, want %v", got.Keys, tt.wantKeys)
				}
			}
			if tt.since.seqno != 0 && tt.feed.steps != nil && tt.feed.afterSeqno != tt.since.seqno {
				t.Fatalf("feed started after %d, want %d", tt.feed.afterSeqno, tt.since.seqno)
			}
		})
	}
}

// TestWatchLoopSinceStalledFeed verifies a feed that never reaches the seqno
// leaves the changes unknown once the context ends, and does not hang.
func TestWatchLoopSinceStalledFeed(t *testing.T) {
	// Stall the feed after one revision short of the wanted seqno.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	feed := &scriptedFeedWorld{stall: true, steps: []scriptedStep{{seqno: 4, changes: &world.ChangeSet{Keys: []string{"a"}}}}}
	since := watchLoopSince{seqno: 3, ok: true}

	// The wait ends with the context and reports unknown changes.
	if got := since.changesThrough(ctx, feed, 9, nil); got != nil {
		t.Fatalf("changes = %+v, want nil", got)
	}
}

// manyQuads returns n distinct quads.
func manyQuads(quadAt func(string) world.GraphQuad, n int) []world.GraphQuad {
	quads := make([]world.GraphQuad, n)
	for i := range quads {
		quads[i] = quadAt(string(rune('a'+i%26)) + string(rune('A'+i/26%26)) + string(rune('0'+i/676)))
	}
	return quads
}
