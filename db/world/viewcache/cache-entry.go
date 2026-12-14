package viewcache

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// revisionEntry is one value computed, or being computed, at revision at.
// Its computation is in one of four states. While computing, done is open.
// When done, done is closed and err is nil. When failed, done is closed and
// err comes from compute. When abandoned, done is closed and err is the
// cancellation of the computation's own context after every caller left.
type revisionEntry struct {
	// name is the key the value is kept under.
	name string
	// done is closed once the fields below are set.
	done chan struct{}
	// waiters counts the callers waiting on the computation, including the
	// computing caller. The computation is abandoned when it falls to zero.
	waiters atomic.Int32
	// abandon cancels the computation's own context while it runs, and is
	// nil once it returns, and for entries recomputed by the cache or
	// detached from it. The cancel func keeps the caller's context, and
	// through it the parts of the value the caller computes, so an entry
	// kept past its computation must not hold it: each kept value would pin
	// the generation of every part its first caller had read.
	abandon atomic.Pointer[context.CancelFunc]
	// gate is the cold read gate of the caller computing the value, or nil.
	// A waiter lends gate its priority until done closes.
	gate block.ColdReadGate
	// at is the revision the value was computed from.
	at    uint64
	value any
	// reads records what computing value read itself. The values it reused
	// keep their own reads, in parts, so a value built from large parts
	// shares their sets instead of copying them.
	reads *world.ReadSet
	// blocks holds the blocks computing value read itself, so eviction
	// keeps them on the disk while the value is kept or a live view built
	// from it keeps the hold.
	blocks *block.RefHold
	// wake is the earliest time the value asked to rerun at, if any.
	wake time.Time
	err  error
	// stale is set before done closes when a change the cache passed while
	// the value computed touched its reads: the value then holds only at
	// revision at.
	stale bool
	// parts are the cached values computing value reused, whose reads are
	// part of value's. Set before done closes.
	parts []*revisionEntry
	// facets are the cached values computing value read through a facet
	// instead: they leave value alone while the sub-keys it read are
	// unchanged. Set before done closes. A catch-up replaces each part
	// under the cache's mtx.
	facets []facetRead
	// finished is set, under the cache's mtx, once done closes and the value
	// is checked against the changes passed while it computed.
	finished bool
	// recent is set, under the cache's mtx, once recent answered the
	// finished value: a catch-up that drops it keeps it as the previous
	// value.
	recent bool
	// merged joins reads and every part's into one set for the views that
	// depend on the value, built once when the first one asks.
	merged     *world.ReadSet
	mergedOnce sync.Once
	// checked joins reads and every part's checked set into the one set the
	// cache indexes a value by when it reaches no part read by facet, built
	// once when the cache first indexes such a value or one built from it.
	// A facet part is replaced on a catch-up, so a value reaching one has no
	// fixed set: the cache indexes it by its own reads and reaches it from
	// its parts (indexLocked).
	checked     *world.ReadSet
	facetFree   bool
	checkedOnce sync.Once
	// loose is set, under the cache's mtx, when the value was indexed while
	// the cache did not keep a part it reads by facet, or a plain part
	// reaching one: the index then holds it by every set it reaches.
	loose bool
	// retired ends once the cache stops keeping the value, for the views
	// that wait on it in place of the value's reads (retirement). Set,
	// with retire, under the cache's mtx when the first such view reads it.
	retired context.Context
	retire  context.CancelFunc
	// budget is the value's state under the cache's byte budget, guarded
	// by the cache's mtx.
	budget budgetEntry
}

// newRevisionEntry creates an unpublished computation at one revision.
func newRevisionEntry(name string, at uint64, gate block.ColdReadGate) *revisionEntry {
	return &revisionEntry{name: name, done: make(chan struct{}), gate: gate, at: at, reads: world.NewReadSet(), blocks: block.NewRefHold()}
}

// own returns the context the entry's computation runs on. It keeps ctx's
// values so view reads, block holds and the cold-read gate attach as before.
// A caller's cancellation or deadline counts as a departure.
// The context ends when every caller waiting on the entry has left, including
// the computing caller counted here, or when release ends it after the
// computation returns. Call own before publishing the entry.
func (e *revisionEntry) own(ctx context.Context) (owned context.Context, release func()) {
	// Keep the caller's values and track its cancellation as a departure.
	owned, cancel := context.WithCancel(context.WithoutCancel(ctx))
	e.abandon.Store(&cancel)
	e.waiters.Store(1)
	stop := context.AfterFunc(ctx, e.leave)

	// End the owned context, stop watching the caller and let go of its
	// context once compute returns.
	return owned, func() {
		stop()
		e.abandon.Store(nil)
		cancel()
	}
}

// leave ends one caller's wait, abandoning the computation when it was the last.
func (e *revisionEntry) leave() {
	if e.waiters.Add(-1) != 0 {
		return
	}
	if abandon := e.abandon.Load(); abandon != nil {
		(*abandon)()
	}
}

// evaluate records the computation's result and direct reads, then its wake
// deadline. The entry is not ready until its caller attaches dependencies,
// checks cache membership and signals completion. tx has the tracking policy
// chosen by the caller. Ordinary and behind computations pass an untracked tx.
func (e *revisionEntry) evaluate(ctx context.Context, tx world.WorldState, compute func(context.Context, world.WorldState) (any, error)) error {
	// Record the result in an evaluation that holds its blocks and reads.
	child, finish := world.WithViewReads(block.WithRefHold(ctx, e.blocks), e.reads)
	e.value, e.err = compute(child, e.reads.Track(tx))
	e.wake = finish()
	return e.err
}

// collectParts collects and attaches the completed computation's dependencies.
// The collector supplies plain and facet reads without exposing its cache to e.
// The caller holds the cache's mtx if the entry is already visible to a catch-up.
func (e *revisionEntry) collectParts(collect func() ([]*revisionEntry, []facetRead)) {
	e.parts, e.facets = collect()
}

// finishComputation marks the result checked for indexing. An entry retained in
// the cache requires its mtx. A behind claim finishes before retention.
// Signaling remains separate because cache indexing or claim removal comes
// next.
func (e *revisionEntry) finishComputation() {
	e.finished = true
}

// signalDone exposes the recorded result to waiters after the caller's final
// cache updates. The computing caller signals exactly once, even on failure.
func (e *revisionEntry) signalDone() {
	close(e.done)
}

// markStale limits the result to its build revision before completion is
// signaled. The caller holds the cache's mtx while checking intervening changes.
func (e *revisionEntry) markStale() {
	e.stale = true
}

// markRecentLocked retains the reader's interest in a finished value, so a
// catch-up keeps it as the previous value. The caller holds the cache's mtx.
func (e *revisionEntry) markRecentLocked() {
	e.recent = true
}

// await waits for the computation or ctx to end. A waiter that leaves returns
// its own context error, and the computation continues while another caller
// waits on it. A blocking waiter lends back its cold-read admission and lends
// the computer its priority while it waits.
func (e *revisionEntry) await(ctx context.Context) error {
	// Completed computations need neither admission lending nor inheritance.
	select {
	case <-e.done:
		return nil
	default:
	}

	// Count this waiter and lend the computer its slot and priority.
	e.waiters.Add(1)
	defer e.leave()
	block.LendColdRead(ctx)
	if e.gate != nil {
		defer e.gate.Inherit(ctx)()
	}

	// Stop waiting when either the computation or this reader finishes.
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// finishedValue returns a completed, successful, unexpired value holding at
// seqno. The done signal makes the computation's fields safe to inspect.
func (e *revisionEntry) finishedValue(seqno uint64) (any, bool) {
	// Read the result only after its computer exposed it.
	select {
	case <-e.done:
	default:
		return nil, false
	}

	// Accept only a result that still holds at the requested revision.
	if e.err != nil || (e.stale && seqno != e.at) || e.expired() {
		return nil, false
	}
	return e.value, true
}

// followsFacets reports whether the completed result reaches a facet, making
// retirement notification useful in place of its full read set.
func (e *revisionEntry) followsFacets() bool {
	// Unpublished dependencies are not safe to inspect without the cache lock.
	select {
	case <-e.done:
	default:
		return false
	}

	// A facet-free result continues to use its ordinary read dependencies.
	_, free := e.checkedSet()
	return !free
}

// retirementLocked returns the context ended when the cache stops keeping e,
// creating it for the first interested view. The caller holds the cache's mtx.
func (e *revisionEntry) retirementLocked() context.Context {
	// Share one retirement signal among all views of this retained entry.
	if e.retired == nil {
		e.retired, e.retire = context.WithCancel(context.Background())
	}
	return e.retired
}

// facetComputations streams the dependencies that may need refreshing without
// exposing their storage. The caller holds the cache's mtx while iterating.
func (e *revisionEntry) facetComputations() iter.Seq2[*revisionEntry, func(context.Context, world.WorldState) (any, error)] {
	return func(yield func(*revisionEntry, func(context.Context, world.WorldState) (any, error)) bool) {
		// Stop as soon as the consumer has enough facet computations.
		for _, facet := range e.facets {
			if !yield(facet.part, facet.compute) {
				return
			}
		}
	}
}

// partDependencies streams the plain cached parts e reused without exposing
// e.parts outside revisionEntry. The caller holds the cache's mtx while
// iterating.
func (e *revisionEntry) partDependencies() iter.Seq[*revisionEntry] {
	return func(yield func(*revisionEntry) bool) {
		// Stop as soon as the consumer has enough plain part dependencies.
		for _, part := range e.parts {
			if !yield(part) {
				return
			}
		}
	}
}

// facetOf returns e's read of part by facet, which a catch-up points at the
// value replacing part, or nil when e reads no facet of it. The caller holds
// the cache's mtx.
func (e *revisionEntry) facetOf(part *revisionEntry) *facetRead {
	for i := range e.facets {
		if e.facets[i].part == part {
			return &e.facets[i]
		}
	}
	return nil
}

// touchedLocked is touched for a value the cache keeps. A loose value counts
// a change to any facet part it reaches as touching it: a part the cache no
// longer keeps is never pointed at its replacement, so a facet left alone
// once would hide the replacement's later reads. The caller holds the cache's
// mtx.
func (e *revisionEntry) touchedLocked(changes *world.ChangeSet, next map[*revisionEntry]*revisionEntry) bool {
	if e.loose {
		return e.touched(changes, nil)
	}
	return e.touched(changes, next)
}

// retireLocked ends e's retirement context, waking the views that read e in
// place of its reads. Call it, holding the cache's mtx, whenever the cache
// stops keeping e.
func (e *revisionEntry) retireLocked() {
	if e.retire != nil {
		e.retire()
	}
}

// detached returns a finished entry with e's value whose own reads are e's
// merged reads, holding none of e's parts. A dropped value kept as a previous
// value keeps no part alive: a part read by facet is replaced on every
// catch-up, so a previous value holding its parts would keep a generation of
// each for as long as the history reaches, which for a large part is
// gigabytes. A value built on the detached entry then counts every change to
// those parts as touching it, facets included, which is only more cautious.
func (e *revisionEntry) detached() *revisionEntry {
	return &revisionEntry{
		name:     e.name,
		done:     e.done,
		at:       e.at,
		value:    e.value,
		reads:    e.viewReads(),
		blocks:   e.blocks,
		wake:     e.wake,
		finished: true,
		recent:   true,
		budget:   budgetEntry{bytes: e.budget.bytes},
	}
}

// expired reports whether the time the value asked to rerun at has passed.
// A value without one reads no clock.
func (e *revisionEntry) expired() bool {
	return !e.wake.IsZero() && !time.Now().Before(e.wake)
}

// touched reports whether changes may alter the value: whether they touch
// its own reads or any part's. Each ReadSet remembers its answer for the last
// ChangeSet, so the parts many values share are checked once per change.
// next holds the values a catch-up already computed again in place of facet
// parts it touched. A facet part in next counts as touching the value only
// when its facet changed, and one not in it counts as a plain part. The
// caller holds the cache's mtx.
func (e *revisionEntry) touched(changes *world.ChangeSet, next map[*revisionEntry]*revisionEntry) bool {
	if e.reads.Touched(changes) {
		return true
	}
	for _, part := range e.parts {
		if part.touched(changes, next) {
			return true
		}
	}
	for _, facet := range e.facets {
		if replaced := next[facet.part]; replaced != nil {
			if facet.changed(facet.part.value, replaced.value) {
				return true
			}
		} else if facet.part.touched(changes, next) {
			return true
		}
	}
	return false
}

// facetRead is a cached value read through a facet: only the sub-keys of the
// part its reader selected, not all of it.
type facetRead struct {
	// part is the cached value, the newest the cache holds for its name.
	part *revisionEntry
	// compute computes the part again.
	compute func(context.Context, world.WorldState) (any, error)
	// changed reports whether the sub-keys the reader selected differ
	// between two values of the part.
	changed func(previous, next any) bool
	// reads are the part's merged reads when the value read it, kept for
	// the views that depend on the value, which wake on every change to the
	// part and find its result.
	reads *world.ReadSet
}

// viewReads returns one read set holding the value's reads and every part's,
// for a view. A view adding each part's set instead would pay a linear
// dedupe per set in its evaluation, and the many values a view reads share
// their merged sets. The set joins each part's merged set by reference, so
// building it costs one join per direct part, not one per set below it. Call
// it once the value is done.
func (e *revisionEntry) viewReads() *world.ReadSet {
	e.mergedOnce.Do(func() {
		// Reuse direct reads or join the immutable reads of each dependency.
		if len(e.parts) == 0 && len(e.facets) == 0 {
			e.merged = e.reads
			return
		}
		sets := make([]*world.ReadSet, 0, 1+len(e.parts)+len(e.facets))
		sets = append(sets, e.reads)
		for _, part := range e.parts {
			sets = append(sets, part.viewReads())
		}
		for _, facet := range e.facets {
			sets = append(sets, facet.reads)
		}
		e.merged = joinedReads(sets)
	})
	return e.merged
}

// joinedReads returns a new read set that joins sets by reference.
func joinedReads(sets []*world.ReadSet) *world.ReadSet {
	// Join the supplied read sets through one view evaluation.
	joined := world.NewReadSet()
	child, finish := world.WithViewReads(context.Background(), joined)
	for _, set := range sets {
		world.AddViewReads(child, set, time.Time{})
	}
	finish()
	return joined
}

// checkedSet returns the one set the cache indexes a value reaching no part
// read by facet by, and whether the value reaches none. The set joins the
// value's reads and each part's checked set by reference, so the many values
// built from a shared part hold it once in the index, and indexing a value
// costs one entry per direct part. Call it once the value is done.
func (e *revisionEntry) checkedSet() (*world.ReadSet, bool) {
	e.checkedOnce.Do(func() {
		// Build one indexed set only when no dependency reaches a facet.
		if len(e.facets) != 0 {
			return
		}
		sets := make([]*world.ReadSet, 0, 1+len(e.parts))
		sets = append(sets, e.reads)
		for _, part := range e.parts {
			set, free := part.checkedSet()
			if !free {
				return
			}
			sets = append(sets, set)
		}
		e.facetFree = true
		if len(e.parts) == 0 {
			e.checked = e.reads
			return
		}
		e.checked = joinedReads(sets)
	})
	return e.checked, e.facetFree
}

// checkedSets lists the sets touched consults for the value: its own reads and
// those of every part it reused and every part it reads by facet,
// transitively, each part once. A part reaching no facet part counts as its
// one checked set. The cache indexes a loose value by them.
func (e *revisionEntry) checkedSets() []*world.ReadSet {
	// Walk each dependency once, using joined sets for facet-free branches.
	var sets []*world.ReadSet
	seen := make(map[*revisionEntry]bool)
	stack := []*revisionEntry{e}
	for len(stack) != 0 {
		next := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[next] {
			continue
		}
		seen[next] = true
		if set, free := next.checkedSet(); free {
			sets = append(sets, set)
			continue
		}
		sets = append(sets, next.reads)
		stack = append(stack, next.parts...)
		for _, facet := range next.facets {
			stack = append(stack, facet.part)
		}
	}
	return sets
}

// indexSetsLocked returns the read sets the cache's index holds e by, and
// sets whether e is loose. kept reports whether the cache keeps a part
// finished. The caller holds the cache's mtx.
func (e *revisionEntry) indexSetsLocked(kept func(*revisionEntry) bool) []*world.ReadSet {
	// A value reaching no facet part has one fixed set.
	if set, free := e.checkedSet(); free {
		return []*world.ReadSet{set}
	}

	// Take the value's own reads and those of its parts reaching no facet
	// part. The cache's reverse maps cover the others while it keeps them.
	e.loose = false
	sets := make([]*world.ReadSet, 1, 1+len(e.parts))
	sets[0] = e.reads
	for part := range e.partDependencies() {
		if set, free := part.checkedSet(); free {
			sets = append(sets, set)
		} else if !kept(part) {
			e.loose = true
		}
	}
	for part := range e.facetComputations() {
		if !kept(part) {
			e.loose = true
		}
	}
	if e.loose {
		return e.checkedSets()
	}
	return sets
}
