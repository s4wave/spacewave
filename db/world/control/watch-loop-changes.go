package world_control

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// errChangesReached ends a change watch once it reaches the wanted seqno.
var errChangesReached = errors.New("changes reached the seqno")

// watchLoopSince is the World seqno a WatchLoopChangesHandler last ran at
// without an error, which the next run's changes start after. The WatchLoop
// executing goroutine owns it.
type watchLoopSince struct {
	// seqno is the World seqno recorded before the last successful run read
	// the World. The run observed every change up to it.
	seqno uint64
	// ok is set when seqno names a successful run.
	ok bool
}

// record notes a finished run of the handler. A run that returned an error may
// have kept partial state, so the next run starts with no changes.
func (s *watchLoopSince) record(seqno uint64, err error) {
	s.seqno, s.ok = seqno, err == nil
}

// changesThrough merges the changes of ws after the last successful run
// through seqno, the seqno of the run about to start. It returns nil when the
// changes are unknown: no previous run, a World that went back to a lower seqno,
// a change feed that is missing, that does not reach back, or that reports more
// changes than the merge limit, and a feed that does not reach seqno in time.
// The returned ChangeSet may run past seqno, and is never Unknown.
func (s *watchLoopSince) changesThrough(ctx context.Context, ws world.WorldState, seqno uint64) *world.ChangeSet {
	// Nothing changed when the World has not moved past the last run, as after
	// a Wake.
	if !s.ok || seqno < s.seqno {
		return nil
	}
	if seqno == s.seqno {
		return &world.ChangeSet{}
	}

	// Merge each revision's changes until the feed reaches the seqno, or
	// stop at the first unknown one.
	watchCtx, cancel := context.WithTimeout(ctx, changesWaitTimeout)
	defer cancel()
	var merged *world.ChangeSet
	err := world.WatchChanges(watchCtx, ws, s.seqno, func(at uint64, next *world.ChangeSet) error {
		merged = world.MergeChangeSets(merged, next, changesMergeLimit, world.UnknownMergeLimit)
		if merged.Unknown || at >= seqno {
			return errChangesReached
		}
		return nil
	})
	if !errors.Is(err, errChangesReached) || merged == nil || merged.Unknown {
		return nil
	}
	return merged
}
