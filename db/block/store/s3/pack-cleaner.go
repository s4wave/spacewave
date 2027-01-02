//go:build !tinygo

package block_store_s3

import (
	"context"
	"encoding/binary"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
)

// ReclaimMode selects what reclaims the bucket's dead blocks.
type ReclaimMode int32

const (
	// ReclaimOff reclaims nothing. It is the zero value so a process that
	// sets no mode deletes nothing. The liveness index is still seeded and
	// moved by every pack write, so a later mode starts from it.
	ReclaimOff ReclaimMode = iota
	// ReclaimDryRun keeps the liveness index from the Volume's removals and
	// the recount, and logs the pack the cleaner would choose with its
	// recheck. It deletes nothing.
	ReclaimDryRun
	// ReclaimContinuous continuously retires, rechecks, copies live blocks
	// into coalesced graph-ordered output packs, compacts small packs,
	// quarantines, and purges dead packs.
	ReclaimContinuous
)

// reclaimModeNames are the names ParseReclaimMode accepts, by mode.
var reclaimModeNames = [...]string{
	ReclaimOff:        "off",
	ReclaimDryRun:     "dry-run",
	ReclaimContinuous: "continuous",
}

// String returns the mode's name.
func (m ReclaimMode) String() string {
	if m < 0 || int(m) >= len(reclaimModeNames) {
		return "unknown"
	}
	return reclaimModeNames[m]
}

// ParseReclaimMode returns the mode named s.
func ParseReclaimMode(s string) (ReclaimMode, error) {
	for m, name := range reclaimModeNames {
		if name == s {
			return ReclaimMode(m), nil //nolint:gosec // m indexes three names.
		}
	}
	return ReclaimOff, errors.Errorf("unknown reclaim mode %q", s)
}

// reclaimMode is the process's reclaim mode, ReclaimOff until set.
var reclaimMode atomic.Int32

// reclaimModeBcast notifies running cleaners whenever reclaimMode changes.
var reclaimModeBcast broadcast.Broadcast

// SetReclaimMode sets the reclaim mode of every pack store in the process. A
// pass or step already running finishes under the mode it started with.
func SetReclaimMode(m ReclaimMode) {
	if reclaimMode.Swap(int32(m)) != int32(m) {
		reclaimModeBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			broadcast()
		})
	}
}

// SwapReclaimMode sets the reclaim mode as SetReclaimMode does, and returns
// the mode it replaced.
func SwapReclaimMode(m ReclaimMode) ReclaimMode {
	prev := ReclaimMode(reclaimMode.Swap(int32(m)))
	if prev != m {
		reclaimModeBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			broadcast()
		})
	}
	return prev
}

// watchReclaimMode returns the current mode and a channel closed on its next
// change.
func watchReclaimMode() (ReclaimMode, <-chan struct{}) {
	var ch <-chan struct{}
	reclaimModeBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		ch = getWaitCh()
	})
	return GetReclaimMode(), ch
}

// GetReclaimMode returns the process's reclaim mode.
func GetReclaimMode() ReclaimMode {
	return ReclaimMode(reclaimMode.Load())
}

const (
	// removedQueueMax bounds the Volume removals waiting for the cleaner. A
	// removal dropped past it only leaves its pack overstated until the
	// recount.
	removedQueueMax = 1 << 16
	// removedBatchWait gathers the removals of nearby commits into one index
	// transaction.
	removedBatchWait = 2 * time.Millisecond
	// recountInterval is the time between two cleaner steps, each recounting
	// one pack and, in dry run, choosing one.
	recountInterval = time.Minute
	// seedInterval is the time between two steps while the recount finds packs
	// with no l/ row, which an existing store has until one round seeds them.
	seedInterval = time.Second
	// defaultRetireDwell is how long a victim stays in PackRetiring before
	// recheck, longer than any upload batch so LocateBlocks hits become
	// tracked local copies.
	defaultRetireDwell = 5 * time.Minute
	// defaultPurgeRetention is how long a victim stays in PackQuarantined
	// with no fallback read before its bucket objects and index rows are
	// purged.
	defaultPurgeRetention = 24 * time.Hour
	// defaultOutputTargetBytes is the target size of a coalesced cleaner
	// output pack.
	defaultOutputTargetBytes = 16 << 20
	// defaultMinReqInterval caps the cleaner's bucket requests to one a
	// second.
	defaultMinReqInterval = time.Second
	// defaultMaxReqBackoff caps exponential backoff after HTTP 429/503
	// SlowDown responses.
	defaultMaxReqBackoff = 60 * time.Second
	// defaultDailyCopyBudget caps the bytes the cleaner reads from victims
	// per UTC day.
	defaultDailyCopyBudget = 20 << 30
)

// cleanerPolicy is how the cleaner chooses a pack, with LFS's cost-benefit
// score: (1-u)*S*age / (c0 + u*S), for live fraction u, size S, and age since
// the pack last lost a block. A pack with no live block comes first.
type cleanerPolicy struct {
	// minDead is the least dead fraction of a pack's bytes it may be chosen at.
	minDead float64
	// minAge is the least time since a pack's row was first written.
	minAge time.Duration
	// c0 is the fixed cost of cleaning one pack, in bytes.
	c0 float64
	// leastAlive leaves the age out of the score, choosing the least-alive
	// pack.
	leastAlive bool
}

// rootLocalityOn enables the root locality selector in continuous mode when
// set. Off by default.
var rootLocalityOn atomic.Bool

// SetRootLocality enables or disables the cleaner's root locality selector.
func SetRootLocality(on bool) {
	rootLocalityOn.Store(on)
}

// GetRootLocality reports whether the cleaner's root locality selector is on.
func GetRootLocality() bool {
	return rootLocalityOn.Load()
}

// childListFunc returns a block's recorded child refs and what they prove, as
// Volume.GetChildList does.
type childListFunc = func(context.Context, *block.BlockRef) ([]*block.BlockRef, block.RefsSource, error)

// liveFunc reports whether the collector still tracks each block, as
// Reclaim's live does.
type liveFunc = func(context.Context, []*block.BlockRef) ([]bool, error)

// defaultCleanerPolicy is the policy of a new store.
var defaultCleanerPolicy = cleanerPolicy{minDead: 0.2, minAge: 24 * time.Hour, c0: 8 << 20}

// packCleaner holds the cleaner's queue of Volume removals and its pacing.
type packCleaner struct {
	// mtx guards queue and dropped.
	mtx sync.Mutex
	// queue holds the removals ObserveRemoved took, in order.
	queue []*block.BlockRef
	// dropped counts the removals a full queue dropped.
	dropped uint64
	// wake holds one pending drain request.
	wake chan struct{}
	// policy chooses the pack.
	policy cleanerPolicy
	// every and seedEvery space the steps, as recountInterval and
	// seedInterval describe.
	every, seedEvery time.Duration
	// failed holds, under mtx, the packs whose last recount hit a packFault.
	// The selector skips them until a recount of the pack succeeds, and the
	// recount tries each again once a round.
	failed map[string]bool
	// unreadable holds, under mtx, the packs a copy could not read a live
	// block of. The selector skips them for the life of the store: a pack's
	// object never changes under its id, and each try downloads it again.
	unreadable map[string]bool
	// recheckID and recheckTail are, under mtx, the last tail the dry run's
	// recheck read from the bucket, which the next recheck of the same pack
	// reuses. A pack's tail never changes under its id.
	recheckID   string
	recheckTail []byte

	// Continuous cleaner settings and pacing state.
	children          childListFunc
	retireDwell       time.Duration
	purgeRetention    time.Duration
	outputTargetBytes uint64
	minReqInterval    time.Duration
	dailyCopyBudget   uint64
	lastReq           time.Time
	reqBackoff        time.Duration
	copyBudgetDay     int64
	copyBytesToday    uint64
	copiedTotal       uint64
}

// noteFault records that pack id's recount hit a packFault, and returns
// whether it had not already.
func (c *packCleaner) noteFault(id string) bool {
	// A store without a cleaner logs every fault.
	if c == nil {
		return true
	}

	// Add the pack once.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.failed[id] {
		return false
	}
	if c.failed == nil {
		c.failed = make(map[string]bool)
	}
	c.failed[id] = true
	return true
}

// noteUnreadable records that a copy could not read a live block of pack id.
func (c *packCleaner) noteUnreadable(id string) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.unreadable == nil {
		c.unreadable = make(map[string]bool)
	}
	c.unreadable[id] = true
}

// clearFault records that pack id's recount succeeded.
func (c *packCleaner) clearFault(id string) {
	if c == nil {
		return
	}
	c.mtx.Lock()
	delete(c.failed, id)
	c.mtx.Unlock()
}

// faulted reports whether pack id's last recount hit a packFault, or a copy
// could not read one of its live blocks.
func (c *packCleaner) faulted(id string) bool {
	if c == nil {
		return false
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.failed[id] || c.unreadable[id]
}

// packFault is a recount error that only the pack's own bucket object or tail
// caused, such as a missing range or a tail that does not parse. The recount
// records it and moves past the pack instead of stalling on it.
type packFault struct {
	// err is the pack's error.
	err error
}

// Error returns the pack's error.
func (f *packFault) Error() string {
	return f.err.Error()
}

// Unwrap returns the pack's error.
func (f *packFault) Unwrap() error {
	return f.err
}

// recountUse is what a recount of one pack is for.
type recountUse int

const (
	// recountStep is a step of the recount round: it writes the cursor at
	// the pack and reads the tail afresh.
	recountStep recountUse = iota
	// recountRecheck is the dry run's recheck of its choice: it leaves the
	// cursor and reuses the cleaner's last recheck tail.
	recountRecheck
)

// newPackCleaner builds the cleaner of a store with a writable index.
func newPackCleaner() *packCleaner {
	return &packCleaner{
		wake:              make(chan struct{}, 1),
		policy:            defaultCleanerPolicy,
		every:             recountInterval,
		seedEvery:         seedInterval,
		retireDwell:       defaultRetireDwell,
		purgeRetention:    defaultPurgeRetention,
		outputTargetBytes: defaultOutputTargetBytes,
		minReqInterval:    defaultMinReqInterval,
		dailyCopyBudget:   defaultDailyCopyBudget,
	}
}

// take returns up to n queued removals.
func (c *packCleaner) take(n int) []*block.BlockRef {
	// Cut the first n removals off the queue.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	n = min(n, len(c.queue))
	refs := c.queue[:n:n]
	c.queue = c.queue[n:]
	if len(c.queue) == 0 {
		c.queue = nil
	}
	return refs
}

// put queues as many of refs as fit under removedQueueMax, counts the rest
// as dropped, and wakes the cleaner loop.
func (c *packCleaner) put(refs []*block.BlockRef) {
	// Queue what fits and count the rest.
	c.mtx.Lock()
	room := removedQueueMax - len(c.queue)
	if len(refs) > room {
		c.dropped += uint64(len(refs) - room) //nolint:gosec // positive.
		refs = refs[:room]
	}
	c.queue = append(c.queue, refs...)
	c.mtx.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

type cleanerEvent uint8

const (
	cleanerDone cleanerEvent = iota
	cleanerWoken
	cleanerTick
	cleanerModeChanged
)

func (c *packCleaner) nextEvent(ctx context.Context, tick <-chan time.Time, modeCh <-chan struct{}) cleanerEvent {
	select {
	case <-ctx.Done():
		return cleanerDone
	case <-modeCh:
		return cleanerModeChanged
	case <-c.wake:
		return cleanerWoken
	case <-tick:
		return cleanerTick
	}
}

// droppedCount returns how many removals put has dropped.
func (c *packCleaner) droppedCount() uint64 {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.dropped
}

// cachedTail returns the last recheck tail if it is pack id's.
func (c *packCleaner) cachedTail(id string) ([]byte, bool) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.recheckID != id {
		return nil, false
	}
	return c.recheckTail, true
}

// keepTail keeps pack id's tail in place of the last recheck tail.
func (c *packCleaner) keepTail(id string, tail []byte) {
	c.mtx.Lock()
	c.recheckID, c.recheckTail = id, tail
	c.mtx.Unlock()
}

// SetChildListFunc registers the Volume child-list lookup used by recount
// spread measurement and the root locality selector.
func (s *PackStore) SetChildListFunc(fn childListFunc) {
	if s.cleaner == nil {
		return
	}
	s.cleaner.mtx.Lock()
	s.cleaner.children = fn
	s.cleaner.mtx.Unlock()
}

// childListLookup returns the registered child-list lookup, or nil.
func (c *packCleaner) childListLookup() childListFunc {
	if c == nil {
		return nil
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.children
}

// ObserveRemoved queues blocks a committed Volume transaction removed, for the
// cleaner to decrement the packs that held their live copies. A removal is a
// free or an eviction, and the cleaner tells them apart with its live
// function. It does not block: it is called on the committing goroutine. It
// queues nothing unless the reclaim mode is ReclaimDryRun or ReclaimContinuous.
func (s *PackStore) ObserveRemoved(refs []*block.BlockRef) {
	// Queue only in dry-run or continuous mode.
	c := s.cleaner
	mode := GetReclaimMode()
	if c == nil || len(refs) == 0 || (mode != ReclaimDryRun && mode != ReclaimContinuous) {
		return
	}

	// Queue what fits, count the rest, and wake the cleaner.
	c.put(refs)
}

// RunCleaner keeps the liveness index and runs the cleaner until ctx ends, in
// the background request class. live reports whether each block is still
// tracked, as Reclaim's live does. In ReclaimDryRun it decrements the packs
// of the dead blocks ObserveRemoved queued, recounts one pack each step, and
// logs the pack it would choose with its recheck. In ReclaimContinuous it also
// retires, rechecks, copies, quarantines and purges victims. Switching back
// from ReclaimContinuous to ReclaimOff lifts every quarantined and retiring
// pack. A store without a writable index returns at once.
func (s *PackStore) RunCleaner(ctx context.Context, live liveFunc) error {
	// Run in the background class.
	c := s.cleaner
	if c == nil {
		return nil
	}
	ctx = block.WithBackground(ctx)

	// Drain removals as they arrive, react to mode changes, and step on the timer.
	//gostyle:timer deadline
	timer := time.NewTimer(c.every)
	defer timer.Stop()
	prevMode, modeCh := watchReclaimMode()
	for {
		switch c.nextEvent(ctx, timer.C, modeCh) {
		case cleanerDone:
			return nil
		case cleanerModeChanged:
			mode, nextCh := watchReclaimMode()
			modeCh = nextCh
			if prevMode == ReclaimContinuous && mode == ReclaimOff {
				if err := s.liftAllActive(ctx); err != nil && ctx.Err() == nil {
					s.le.WithError(err).Warn("pack cleaner: unable to lift quarantined packs on mode off")
				}
			}
			prevMode = mode
		case cleanerWoken:
			if err := sleep(ctx, removedBatchWait); err != nil {
				return nil
			}
			if err := s.drainRemoved(ctx, live); err != nil && ctx.Err() == nil {
				s.le.WithError(err).Warn("pack cleaner: unable to apply volume removals")
			}
		case cleanerTick:
			next := c.every
			switch GetReclaimMode() {
			case ReclaimDryRun:
				seeding, err := s.cleanerStep(ctx, live)
				if err != nil && ctx.Err() == nil {
					s.le.WithError(err).Warn("pack cleaner: step failed")
				}
				if seeding {
					next = c.seedEvery
				}
			case ReclaimContinuous:
				seeding, err := s.continuousTick(ctx, live, time.Now())
				if err != nil && ctx.Err() == nil {
					s.le.WithError(err).Warn("pack cleaner: continuous step failed")
				}
				if seeding {
					next = c.seedEvery
				}
			}
			timer.Reset(next)
		}
	}
}

// cleanerStep recounts the next pack, after the pack table loads, and unless
// that pack had no row yet, runs the dry run's choice. Returns whether the
// recount is still seeding.
func (s *PackStore) cleanerStep(ctx context.Context, live liveFunc) (bool, error) {
	// Recount the next pack.
	if err := s.loadEntries(ctx); err != nil {
		return false, err
	}
	res, err := s.recountNext(ctx, live)
	if err != nil || res.seeded {
		return res.seeded, err
	}

	// Choose a pack once the recount has seeded the rows.
	_, err = s.dryRun(ctx, live, time.Now())
	return false, err
}

// drainRemoved applies the queued removals in batches of indexScanBatchKeys,
// after the pack table loads.
func (s *PackStore) drainRemoved(ctx context.Context, live liveFunc) error {
	// A decrement maps a pack number through the table, which a restarted
	// store loads on first use.
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	for {
		refs := s.cleaner.take(indexScanBatchKeys)
		if len(refs) == 0 {
			return nil
		}
		if err := s.index.decrementDead(ctx, refs, live); err != nil {
			return err
		}
	}
}

// decrementDead decrements the pack each of refs' h row names, for the refs
// live reports dead. It reads the rows first, asks live only about the blocks
// a pack holds, and decrements in one write transaction that reads each row
// again.
func (x *packIndex) decrementDead(ctx context.Context, refs []*block.BlockRef, live liveFunc) error {
	// Keep the refs whose row names a pack.
	var held []*block.BlockRef
	err := x.readRows(ctx, refs, func(i int, v hashValue) {
		if _, ok := x.soleOwner(v.num); ok {
			held = append(held, refs[i])
		}
	})
	if err != nil || len(held) == 0 {
		return err
	}

	// Ask live about them.
	alive, err := live(ctx, held)
	if err != nil {
		return err
	}
	if len(alive) != len(held) {
		return errors.Errorf("live returned %d results for %d blocks", len(alive), len(held))
	}

	// Decrement the packs of the dead ones.
	return kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return x.store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		deltas := make(liveDeltas)
		for i, ref := range held {
			if alive[i] {
				continue
			}
			value, ok, err := tx.Get(ctx, hashRowKey(packfile.BlockKey(ref.GetHash())))
			if err != nil {
				return err
			}
			if v, parsed := parseHashValue(value); ok && parsed {
				deltas.add(x, v, -1)
			}
		}
		return deltas.apply(ctx, tx, time.Now())
	})
}

// readRows reads the h row of each of refs in one read transaction, calling fn
// with the index of each ref that has one.
func (x *packIndex) readRows(ctx context.Context, refs []*block.BlockRef, fn func(i int, v hashValue)) error {
	// Read every row in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	for i, ref := range refs {
		value, ok, err := tx.Get(ctx, hashRowKey(packfile.BlockKey(ref.GetHash())))
		if err != nil {
			return err
		}
		if v, parsed := parseHashValue(value); ok && parsed {
			fn(i, v)
		}
	}
	return nil
}

// recountResult is one recount step.
type recountResult struct {
	// id is the pack counted, "" when the table has no indexed pack.
	id string
	// round is the recount round of the step.
	round uint32
	// seeded reports that the pack had no l/ row before the step.
	seeded bool
	// row is the row the step wrote.
	row liveRow
	// fault is the packFault the step recorded and moved past, or nil.
	fault error
	// cost is the work of the step.
	cost recountCost
}

// recountCost is the work of recounting one pack.
type recountCost struct {
	// keys is the block keys read from the tail.
	keys int
	// tailBytes is the bytes read from the bucket, 0 when the tail was local.
	tailBytes uint64
	// liveCalls is the calls to live.
	liveCalls int
	// took is the step's wall time.
	took time.Duration
}

// recountNext recounts the indexed pack after the last one the recount
// counted, in id order, starting the next round after the last pack.
func (s *PackStore) recountNext(ctx context.Context, live liveFunc) (recountResult, error) {
	// Read the cursor and choose the next indexed pack.
	round, cursor, err := s.index.readRecount(ctx)
	if err != nil {
		return recountResult{}, err
	}
	id, wrapped := s.index.nextIndexed(cursor)
	if id == "" {
		return recountResult{}, nil
	}
	if wrapped {
		round++
	}

	// Count it and move the cursor.
	res, err := s.recountPack(ctx, id, round, recountStep, live)
	var fault *packFault
	switch {
	case errors.Is(err, ErrNotFound):
		// The pack left the bucket: the next listing drops it. Move on.
		return res, s.index.writeRecount(ctx, round, id)
	case errors.As(err, &fault):
		// Record the bad pack and move on; the next round tries it again.
		s.noteFault(id, err)
		res.fault = err
		return res, s.index.writeRecount(ctx, round, id)
	case err == nil:
		s.cleaner.clearFault(id)
	}
	return res, err
}

// noteFault records the packFault err of pack id, and logs it the first time.
func (s *PackStore) noteFault(id string, err error) {
	le := s.le.WithField("pack", id).WithError(err)
	if s.cleaner.noteFault(id) {
		le.Warn("pack cleaner: skipping a pack whose recount failed")
		return
	}
	le.Debug("pack cleaner: recount of a skipped pack failed again")
}

// readRecount reads the recount's round and the last pack it counted.
func (x *packIndex) readRecount(ctx context.Context) (uint32, string, error) {
	// Read the row; its absence is round 0 before any pack.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return 0, "", err
	}
	defer tx.Discard()
	value, ok, err := tx.Get(ctx, []byte(indexRecountKey))
	if err != nil || !ok || len(value) < 4 {
		return 0, "", err
	}
	return binary.BigEndian.Uint32(value), string(value[4:]), nil
}

// writeRecount records the recount's round and the last pack it counted.
func (x *packIndex) writeRecount(ctx context.Context, round uint32, id string) error {
	return kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return x.store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		return putRecount(ctx, tx, round, id)
	})
}

// putRecount writes the recount cursor in tx.
func putRecount(ctx context.Context, tx kvtx.Tx, round uint32, id string) error {
	return tx.Set(ctx, []byte(indexRecountKey), append(binary.BigEndian.AppendUint32(nil, round), id...))
}

// nextIndexed returns the least indexed pack id after cursor, or the least
// indexed pack id with wrapped set when none follows it. A pack the indexer
// has not finished is skipped: its h rows are not all written, so counting it
// would understate it.
func (x *packIndex) nextIndexed(cursor string) (id string, wrapped bool) {
	// Find the least indexed id, and the least after cursor.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	var first string
	for pid, row := range x.rows {
		if !row.indexed {
			continue
		}
		if first == "" || pid < first {
			first = pid
		}
		if pid > cursor && (id == "" || pid < id) {
			id = pid
		}
	}

	// Wrap to the first when none follows the cursor.
	if id == "" {
		return first, true
	}
	return id, cursor == ""
}

// recountPack counts the live blocks of pack id from its index tail, as the
// liveness invariants describe, and writes its l/ row with round, and the
// recount cursor at the pack for a recountStep. Returns ErrNotFound when the
// table, the index or the bucket no longer holds the pack, and a packFault
// when the pack's object or tail fails.
func (s *PackStore) recountPack(ctx context.Context, id string, round uint32, use recountUse, live liveFunc) (recountResult, error) {
	// Read the pack's number.
	start := time.Now()
	res := recountResult{id: id, round: round}
	x := s.index
	num, ok := x.packNum(id)
	if !ok {
		return res, ErrNotFound
	}

	// Read its entry.
	entry, err := x.readEntry(ctx, id)
	if err != nil {
		return res, err
	}
	if entry == nil {
		return res, ErrNotFound
	}

	// Read its keys from the local tail, or from the bucket.
	tail, found, err := x.Get(ctx, id)
	if err != nil {
		return res, err
	}
	if !found {
		tail, res.cost.tailBytes, err = s.readTail(ctx, entry, use == recountRecheck)
		if err != nil {
			return res, s.asFault(ctx, err)
		}
	}

	// Prepare batch accumulators and closure for counting live blocks and spread.
	var row liveRow
	var batch []*kvfile.IndexEntry
	var countErr error
	childLookup := s.cleaner.childListLookup()
	spreadPacks := make(map[string]struct{})
	flush := func() error {
		// Count one batch, optionally measure external structure spread, and clear it.
		n, b, liveRefs, err := x.countLiveRefs(ctx, num, batch, live)
		row.live += n
		row.liveBytes += b
		res.cost.liveCalls++
		if err == nil && childLookup != nil && len(liveRefs) > 0 {
			err = x.collectSpreadPacks(ctx, id, liveRefs, childLookup, spreadPacks)
		}
		batch = batch[:0]
		countErr = err
		return err
	}

	// Scan the tail in indexScanBatchKeys batches.
	err = packfile.ScanIndexTail(tail, entry.GetSizeBytes(), func(ie *kvfile.IndexEntry) error {
		// Total every block and batch it for counting.
		row.blocks++
		row.bytes += ie.GetSize()
		batch = append(batch, ie)
		if len(batch) == indexScanBatchKeys {
			return flush()
		}
		return nil
	})
	if err == nil && len(batch) != 0 {
		err = flush()
	}
	if err != nil {
		// An error the scan raised, not the count, is the tail's.
		if countErr == nil {
			err = s.asFault(ctx, err)
		}
		return res, errors.Wrap(err, "recount pack "+id)
	}
	res.cost.keys = int(row.blocks)

	// Write the row, unless the pack left the table meanwhile. A pack with
	// no row yet was born when its entry was created.
	born := time.Now().Unix()
	if at := entry.GetCreatedAt(); at != nil && at.AsTime().Unix() > 0 {
		born = at.AsTime().Unix()
	}
	row.round = round
	row.spread = uint32(len(spreadPacks)) //nolint:gosec // pack count fits uint32.
	res.row, res.seeded, err = x.putCountedRow(ctx, id, row, born, use == recountStep)
	res.cost.took = time.Since(start)
	return res, err
}

// readEntry reads the cached entry of pack id, nil when the index has none.
func (x *packIndex) readEntry(ctx context.Context, id string) (*packfile.PackfileEntry, error) {
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	return getEntry(ctx, tx, id)
}

// countLiveRefs counts the live blocks and value bytes of entries in pack num
// and returns the live BlockRefs.
func (x *packIndex) countLiveRefs(ctx context.Context, num uint32, entries []*kvfile.IndexEntry, live liveFunc) (uint32, uint64, []*block.BlockRef, error) {
	// Parse the keys.
	refs := make([]*block.BlockRef, len(entries))
	for i, ie := range entries {
		h, err := packfile.ParseBlockKey(ie.GetKey())
		if err != nil {
			return 0, 0, nil, err
		}
		refs[i] = block.NewBlockRef(h)
	}

	// Keep the blocks no other pack serves.
	served := make([]bool, len(entries))
	err := x.readRows(ctx, refs, func(i int, v hashValue) {
		served[i] = x.servedElsewhere(v.num, num)
	})
	if err != nil {
		return 0, 0, nil, err
	}
	var named []*block.BlockRef
	sizes := make([]uint64, 0, len(entries))
	for i, ref := range refs {
		if !served[i] {
			named = append(named, ref)
			sizes = append(sizes, entries[i].GetSize())
		}
	}
	if len(named) == 0 {
		return 0, 0, nil, nil
	}

	// Ask live about them.
	alive, err := live(ctx, named)
	if err != nil {
		return 0, 0, nil, err
	}
	if len(alive) != len(named) {
		return 0, 0, nil, errors.Errorf("live returned %d results for %d blocks", len(alive), len(named))
	}
	var n uint32
	var b uint64
	var liveRefs []*block.BlockRef
	for i, ok := range alive {
		if ok {
			n++
			b += sizes[i]
			liveRefs = append(liveRefs, named[i])
		}
	}
	return n, b, liveRefs, nil
}

// collectSpreadPacks adds the distinct registered non-retiring packs other
// than ownID that hold any child of liveRefs into out.
func (x *packIndex) collectSpreadPacks(
	ctx context.Context,
	ownID string,
	liveRefs []*block.BlockRef,
	children childListFunc,
	out map[string]struct{},
) error {
	// Gather child refs for each structure block in liveRefs.
	var childRefs []*block.BlockRef
	for _, ref := range liveRefs {
		kids, src, err := children(ctx, ref)
		if err != nil {
			return err
		}
		if src == block.RefsUnknown || len(kids) == 0 {
			continue
		}
		childRefs = append(childRefs, kids...)
	}
	if len(childRefs) == 0 {
		return nil
	}

	// Resolve each child's h row in one read snapshot.
	return x.readRows(ctx, childRefs, func(_ int, v hashValue) {
		id, sole := x.soleOwner(v.num)
		if !sole || id == ownID {
			return
		}
		if st, known := x.heldState(id); known && st == PackRegistered {
			out[id] = struct{}{}
		}
	})
}

// asFault wraps err, an error of the pack's object or tail, as a packFault,
// unless ctx ended or the pack is gone.
func (s *PackStore) asFault(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, ErrNotFound) {
		return err
	}
	return &packFault{err: err}
}

// readTail reads the index tail of the pack of entry from the bucket, and
// returns it with the bytes read. With recheck set it reuses, and then keeps,
// the cleaner's last recheck tail.
func (s *PackStore) readTail(ctx context.Context, entry *packfile.PackfileEntry, recheck bool) ([]byte, uint64, error) {
	// Reuse the last recheck's tail of the same pack.
	c := s.cleaner
	if !recheck || c == nil {
		return s.fetchTail(ctx, entry)
	}
	id := entry.GetId()
	if tail, ok := c.cachedTail(id); ok {
		return tail, 0, nil
	}

	// Read it and keep it in place of the last.
	tail, read, err := s.fetchTail(ctx, entry)
	if err != nil {
		return nil, read, err
	}
	c.keepTail(id, tail)
	return tail, read, nil
}

// fetchTail reads the index tail of the pack of entry from the bucket, and
// returns it with the bytes read.
func (s *PackStore) fetchTail(ctx context.Context, entry *packfile.PackfileEntry) ([]byte, uint64, error) {
	// Read the tail's ranges, counting their bytes.
	var read uint64
	key := s.prefix + packDir + entry.GetId()
	readRange := func(ctx context.Context, off int64, length int) ([]byte, error) {
		read += uint64(length) //nolint:gosec // length is a nonnegative read length.
		data, err := s.client.GetObjectRange(ctx, s.bucket, key, off, length)
		s.reads.downloaded(readIndex, len(data))
		return data, err
	}
	tail, err := packfile.ReadIndexTail(ctx, entry.GetSizeBytes(), packfile.IndexTailReadSize(entry.GetBlockCount()), readRange)
	return tail, read, err
}

// cleanerChoice is the pack the selector chose, with its index row and the
// recheck's.
type cleanerChoice struct {
	// id is the chosen pack.
	id string
	// score is its cost-benefit score, +Inf for a pack with no live block.
	score float64
	// index is its l/ row when chosen.
	index liveRow
	// recheck is the row its recount wrote.
	recheck liveRow
	// cost is the work of the recheck.
	cost recountCost
}

// selectPack streams over the l/ rows and returns the eligible registered pack
// with the highest score under the cleaner's policy, nil when none is. A pack
// whose last recount hit a packFault is not eligible.
func (s *PackStore) selectPack(ctx context.Context, now time.Time) (*cleanerChoice, error) {
	// Keep the best-scoring row of a registered pack.
	policy := s.cleaner.policy
	var best *cleanerChoice
	err := s.index.scanLiveRows(ctx, func(id string, row liveRow) {
		if state, known := s.index.heldState(id); !known || state != PackRegistered || s.cleaner.faulted(id) {
			return
		}
		score, ok := policy.score(row, now)
		if ok && (best == nil || score > best.score) {
			best = &cleanerChoice{id: id, score: score, index: row}
		}
	})
	return best, err
}

// score returns a row's cost-benefit score, and false when the policy does not
// let its pack be chosen.
func (p cleanerPolicy) score(r liveRow, now time.Time) (float64, bool) {
	// A pack must be old enough and dead enough.
	if r.blocks == 0 || now.Sub(time.Unix(r.born, 0)) < p.minAge {
		return 0, false
	}
	size, u := float64(r.bytes), float64(r.live)/float64(r.blocks)
	if r.bytes != 0 {
		u = float64(r.liveBytes) / size
	}
	if r.live == 0 {
		return math.Inf(1), true
	}
	if 1-u < p.minDead {
		return 0, false
	}

	// Weigh the dead bytes by the time since the pack last lost one.
	age := 1.0
	if !p.leastAlive {
		since := r.died
		if since == 0 {
			since = r.born
		}
		age = max(now.Sub(time.Unix(since, 0)).Seconds(), 1)
	}
	return (1 - u) * size * age / (p.c0 + u*size), true
}

// dryRun chooses a pack as the cleaner would, rechecks it with a recount, and
// logs the index's counts beside the recheck's. It deletes nothing. Returns
// the choice, nil when no pack is eligible or the recheck hit a packFault,
// which makes the pack ineligible.
func (s *PackStore) dryRun(ctx context.Context, live liveFunc, now time.Time) (*cleanerChoice, error) {
	// Choose a pack from the index.
	choice, err := s.selectPack(ctx, now)
	if err != nil || choice == nil {
		return nil, err
	}

	// Recheck it against the h rows and live.
	round, _, err := s.index.readRecount(ctx)
	if err != nil {
		return nil, err
	}
	res, err := s.recountPack(ctx, choice.id, round, recountRecheck, live)
	var fault *packFault
	if errors.As(err, &fault) {
		// Skip the bad pack from the next choice on.
		s.noteFault(choice.id, err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	choice.recheck, choice.cost = res.row, res.cost

	// Log both.
	dropped := s.cleaner.droppedCount()
	s.le.WithField("pack", choice.id).
		WithField("score", choice.score).
		WithField("index-live", choice.index.live).
		WithField("index-blocks", choice.index.blocks).
		WithField("index-live-bytes", choice.index.liveBytes).
		WithField("recheck-live", res.row.live).
		WithField("recheck-blocks", res.row.blocks).
		WithField("recheck-live-bytes", res.row.liveBytes).
		WithField("bytes", res.row.bytes).
		WithField("tail-bytes-read", res.cost.tailBytes).
		WithField("removals-dropped", dropped).
		Info("pack cleaner dry run: would clean pack")
	return choice, nil
}
