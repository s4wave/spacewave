package world_block

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// followCompareTimeout bounds the comparison of a reported head against the
// published head, including waits for blocks a member has not served. A
// comparison that runs longer reports the head as Unknown, as a head without
// a summary always was, so the bound trades only precision for install delay.
const followCompareTimeout = 2 * time.Second

// reportedChanges compares a head the Authority reported against the
// published head p and returns the changes between them, or nil when the
// head needs no comparison or the comparison failed.
//
// A head this engine committed registered its writer's summary before Admit,
// and the feed finds it by its exact roots, so such a head is not compared.
// Any other head, such as one another member wrote, would otherwise reach
// every change watcher as Unknown and wake all of them. The comparison skips
// every subtree the two roots share, so it reads blocks in proportion to the
// change, and lists at most changeDiffLimit keys before reporting Unknown.
//
// The caller installs the result only while p is still the published head, so
// the changes are exactly those from the notice's predecessor to ref. The
// comparison runs without the Engine lock and holds p so its storage stays
// readable until it returns.
func (e *Engine) reportedChanges(ctx context.Context, p *publishedHead, ref *bucket.ObjectRef, store block.StoreOps) *changeSummary {
	// Leave a head with registered writer evidence to the feed.
	if e.followSkipCompare.Load() || e.pendingRegistered(p.rootRef(), ref.GetRootRef()) {
		return nil
	}

	// Hold the published head for the comparison, unless it already retired.
	if !p.tryHold() {
		return nil
	}
	defer p.release()

	// Open both World roots within the bound.
	ctx, cancel := context.WithTimeout(ctx, followCompareTimeout)
	defer cancel()
	before, err := e.baseRoot.FollowRef(ctx, p.cloneRef())
	if err != nil {
		return nil
	}
	defer before.Release()
	after, err := e.baseRoot.FollowRef(ctx, ref)
	if err != nil {
		return nil
	}
	defer after.Release()

	// List the keys that differ, unless there are too many to list.
	_, beforeBcs := before.BuildTransactionWithStore(nil, store)
	_, afterBcs := after.BuildTransactionWithStore(nil, store)
	changes, err := WorldChanges(ctx, beforeBcs, afterBcs, changeDiffLimit)
	if err != nil || changes.Unknown {
		return nil
	}
	return newComparedSummary(changes)
}

// pendingRegistered reports whether a writer of this engine registered
// evidence for the exact transition from before to after, confirmed or not.
func (e *Engine) pendingRegistered(before, after *block.BlockRef) bool {
	for i := range e.pendingChanges {
		p := e.pendingChanges[i].Load()
		if p != nil && p.base.EqualsRef(before) && p.root.EqualsRef(after) {
			return true
		}
	}
	return false
}

// newComparedSummary wraps a ChangeSet that a comparison of two World roots
// listed as an already materialized summary.
func newComparedSummary(changes *world.ChangeSet) *changeSummary {
	s := &changeSummary{}
	s.once.Do(func() { s.changes = changes })
	return s
}
