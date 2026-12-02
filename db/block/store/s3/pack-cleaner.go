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
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
)

// ReclaimMode selects what reclaims the bucket's dead blocks.
type ReclaimMode int32

const (
	// ReclaimFenced runs the fenced Reclaim pass the Space's storage reclaim
	// schedules. It is the zero value, so a process that sets no mode
	// reclaims as stores did before the cleaner existed.
	ReclaimFenced ReclaimMode = iota
	// ReclaimOff reclaims nothing. The liveness index is still seeded and
	// moved by every pack write, so a later mode starts from it.
	ReclaimOff
	// ReclaimDryRun keeps the liveness index from the Volume's removals and
	// the recount, and logs the pack the cleaner would choose with its
	// recheck. It deletes nothing.
	ReclaimDryRun
)

// reclaimModeNames are the names ParseReclaimMode accepts, by mode.
var reclaimModeNames = [...]string{ReclaimOff: "off", ReclaimFenced: "fenced", ReclaimDryRun: "dry-run"}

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
	return ReclaimFenced, errors.Errorf("unknown reclaim mode %q", s)
}

// reclaimMode is the process's reclaim mode, ReclaimFenced until set.
var reclaimMode atomic.Int32

// SetReclaimMode sets the reclaim mode of every pack store in the process. A
// pass or step already running finishes under the mode it started with.
func SetReclaimMode(m ReclaimMode) {
	reclaimMode.Store(int32(m))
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
}

// newPackCleaner builds the cleaner of a store with a writable index.
func newPackCleaner() *packCleaner {
	return &packCleaner{
		wake:      make(chan struct{}, 1),
		policy:    defaultCleanerPolicy,
		every:     recountInterval,
		seedEvery: seedInterval,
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

// ObserveRemoved queues blocks a committed Volume transaction removed, for the
// cleaner to decrement the packs that held their live copies. A removal is a
// free or an eviction, and the cleaner tells them apart with its live
// function. It does not block: it is called on the committing goroutine. It
// queues nothing unless the reclaim mode is ReclaimDryRun.
func (s *PackStore) ObserveRemoved(refs []*block.BlockRef) {
	// Queue only in dry-run mode.
	c := s.cleaner
	if c == nil || len(refs) == 0 || GetReclaimMode() != ReclaimDryRun {
		return
	}

	// Queue what fits, count the rest, and wake the cleaner.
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

// RunCleaner keeps the liveness index and runs the cleaner until ctx ends, in
// the background request class. live reports whether each block is still
// tracked, as Reclaim's live does. In ReclaimDryRun it decrements the packs
// of the dead blocks ObserveRemoved queued, recounts one pack each step, and
// logs the pack it would choose with its recheck. In other modes it waits. A
// store without a writable index returns at once.
func (s *PackStore) RunCleaner(ctx context.Context, live liveFunc) error {
	// Run in the background class.
	c := s.cleaner
	if c == nil {
		return nil
	}
	ctx = block.WithBackground(ctx)

	// Drain removals as they arrive, and step on the timer.
	//gostyle:timer deadline
	timer := time.NewTimer(c.every)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.wake:
			if err := sleep(ctx, removedBatchWait); err != nil {
				return nil
			}
			if err := s.drainRemoved(ctx, live); err != nil && ctx.Err() == nil {
				s.le.WithError(err).Warn("pack cleaner: unable to apply volume removals")
			}
		case <-timer.C:
			next := c.every
			if GetReclaimMode() == ReclaimDryRun {
				seeding, err := s.cleanerStep(ctx, live)
				if err != nil && ctx.Err() == nil {
					s.le.WithError(err).Warn("pack cleaner: step failed")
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
	res, err := s.recountPack(ctx, id, round, true, live)
	if errors.Is(err, ErrNotFound) {
		// The pack left the bucket: the next listing drops it. Move on.
		return res, s.index.writeRecount(ctx, round, id)
	}
	return res, err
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
// recount cursor at the pack when cursor is set. Returns ErrNotFound when the
// table, the index or the bucket no longer holds the pack.
func (s *PackStore) recountPack(ctx context.Context, id string, round uint32, cursor bool, live liveFunc) (recountResult, error) {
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
		tail, res.cost.tailBytes, err = s.fetchTail(ctx, entry)
		if err != nil {
			return res, err
		}
	}

	// Count the blocks in batches: a block is live in this pack when its h
	// row names the pack's number and live reports it live.
	var row liveRow
	var batch []*kvfile.IndexEntry
	flush := func() error {
		// Count one batch and clear it.
		n, b, err := x.countLive(ctx, num, batch, live)
		row.live += n
		row.liveBytes += b
		res.cost.liveCalls++
		batch = batch[:0]
		return err
	}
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
	res.row, res.seeded, err = x.putCountedRow(ctx, id, row, born, cursor)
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

// countLive counts the blocks of index entries whose h row names pack num and
// that live reports live, with their value bytes.
func (x *packIndex) countLive(ctx context.Context, num uint32, entries []*kvfile.IndexEntry, live liveFunc) (uint32, uint64, error) {
	// Read the rows and keep the blocks this pack's number holds.
	refs := make([]*block.BlockRef, len(entries))
	sizes := make([]uint64, 0, len(entries))
	var named []*block.BlockRef
	for i, ie := range entries {
		h, err := packfile.ParseBlockKey(ie.GetKey())
		if err != nil {
			return 0, 0, err
		}
		refs[i] = block.NewBlockRef(h)
	}
	err := x.readRows(ctx, refs, func(i int, v hashValue) {
		if v.num == num {
			named = append(named, refs[i])
			sizes = append(sizes, entries[i].GetSize())
		}
	})
	if err != nil || len(named) == 0 {
		return 0, 0, err
	}

	// Ask live about them.
	alive, err := live(ctx, named)
	if err != nil {
		return 0, 0, err
	}
	if len(alive) != len(named) {
		return 0, 0, errors.Errorf("live returned %d results for %d blocks", len(alive), len(named))
	}
	var n uint32
	var b uint64
	for i, ok := range alive {
		if ok {
			n++
			b += sizes[i]
		}
	}
	return n, b, nil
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
}

// selectPack streams over the l/ rows and returns the eligible registered pack
// with the highest score under the cleaner's policy, nil when none is.
func (s *PackStore) selectPack(ctx context.Context, now time.Time) (*cleanerChoice, error) {
	// Keep the best-scoring row of a registered pack.
	policy := s.cleaner.policy
	var best *cleanerChoice
	err := s.index.scanLiveRows(ctx, func(id string, row liveRow) {
		if state, known := s.index.heldState(id); !known || state != PackRegistered {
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
// the choice, nil when no pack is eligible.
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
	res, err := s.recountPack(ctx, choice.id, round, false, live)
	if err != nil {
		return nil, err
	}
	choice.recheck = res.row

	// Log both.
	s.cleaner.mtx.Lock()
	dropped := s.cleaner.dropped
	s.cleaner.mtx.Unlock()
	s.le.WithField("pack", choice.id).
		WithField("score", choice.score).
		WithField("index-live", choice.index.live).
		WithField("index-blocks", choice.index.blocks).
		WithField("index-live-bytes", choice.index.liveBytes).
		WithField("recheck-live", res.row.live).
		WithField("recheck-blocks", res.row.blocks).
		WithField("recheck-live-bytes", res.row.liveBytes).
		WithField("bytes", res.row.bytes).
		WithField("removals-dropped", dropped).
		Info("pack cleaner dry run: would clean pack")
	return choice, nil
}
