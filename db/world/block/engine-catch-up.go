package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
)

// catchUpSubscriber resolves the retained span from start to the worker's
// captured base. Without a start it reports the published head as unknown.
// Registration precedes the capture, so handOut covers every later advance.
func (e *Engine) catchUpSubscriber(ctx context.Context, w *engineChangeWatch, sub *changeSubscriber, start *watchedHead) error {
	// Capture the base and its evidence without publication authority.
	locked := e.changeBcast.Lock()
	if e.feedClosed {
		locked.Unlock()
		return e.closedErr()
	}
	head := w.baseHeadLocked()
	plan := watchSpanPlan{unknown: world.UnknownCatchUpGap}
	if start != nil {
		plan = e.watchSpanPlanLocked(start.publication, start.ref, w.basePublication)
	} else if p := e.pub.Load(); p != nil {
		head = feedHead{seqno: p.seqno, publication: p.publication, root: p.rootRef()}
	}
	locked.Unlock()

	// Merge outside either shared lock, respecting caller cancellation.
	if err := ctx.Err(); err != nil {
		return err
	}
	sub.add(head, resolveWatchSpan(plan))
	return nil
}

// resolveWatchSpan materializes and merges only proven transition summaries.
func resolveWatchSpan(plan watchSpanPlan) *world.ChangeSet {
	// Missing evidence is Unknown, never empty, including after restart.
	if plan.unknown != "" {
		return world.NewUnknownChangeSet(plan.unknown)
	}

	// Reuse an adjacent transition's immutable summary without copying its names.
	if len(plan.recorded) == 1 {
		return plan.recorded[0].materialize()
	}

	// A union preserves intermediate changes even when endpoint trees agree.
	merged := world.NewChangeMerger(changeDiffLimit, world.UnknownWatcherLag)
	for _, summary := range plan.recorded {
		merged.Add(summary.materialize())
		if merged.Unknown() {
			break
		}
	}
	return merged.Changes()
}
