package s4db

import (
	"bytes"
	"sort"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

// lookupInFlight bounds the run lookups a foreground batch keeps in flight, as
// the design's commit and GetBatch keep up to 32 reads outstanding.
// bgLookupInFlight bounds background batch fanout so background upkeep does
// not saturate CPU or storage I/O against foreground requests.
const (
	lookupInFlight   = 32
	bgLookupInFlight = 4
)

// lookupSlow is the lookup time past which a batch starts more workers. A
// lookup that slow read the device, where overlapping reads pays. One served
// from the block cache or the page cache runs faster inline than a worker
// starts, and the scaling test measured workers doubling a hot batch's time.
const lookupSlow = 100 * time.Microsecond

// lookupExtentKey identifies one distinct run data-block extent within a batch.
type lookupExtentKey struct {
	// run is the immutable run ID.
	run uint64
	// off is the byte offset of the data block in the file.
	off uint64
	// n is the byte length of the data block.
	n uint32
}

// lookupPendingKey tracks one unresolved key's cursor across candidate runs
// during extent-grouped slow-path batch lookups.
type lookupPendingKey struct {
	// origIdx is the caller's index in keys.
	origIdx int
	// hash is the cached xxhash64 filter hash for keys[origIdx].
	hash uint64
	// levelIdx is the next level slice index in st.m.levelSlices().
	levelIdx int
	// runIdx is the next run index within levels[levelIdx].
	runIdx int
}

// lookupExtentGroup collects all pending keys in a round that resolve to the
// same (run, off, n) data-block extent so that extent is read at most once.
type lookupExtentGroup struct {
	// rr is the owning runReader.
	rr *runReader
	// at is the verified extent ref from the fence index.
	at ref
	// members holds indices into pending for keys sharing this extent.
	members []int
}

// lookupEach looks up the keys order indexes, in that order, or every key
// in index order when order is nil, in st, and calls fn with the key's index
// and its result. A key the memtable decides is answered at once. The rest
// go to the runs in order, inline until one lookup takes lookupSlow, and then
// grouped by distinct (run, offset, length) extent across up to lookupInFlight
// workers so cold reads overlap without parallel duplicate extent reads.
// fn runs concurrently for distinct indices. With cache false the lookups
// read around the block cache, for a background pass, and an inline value fn
// receives lasts only until fn returns.
func (db *DB) lookupEach(st *state, keys [][]byte, order []int, cache bool, fn func(i int, v value, found bool) error) error {
	return db.lookupEachWith(st, keys, order, cache, nil, fn)
}

// lookupEachWith is lookupEach with an optional snapshot-scoped background
// block cache shared across the call's workers.
func (db *DB) lookupEachWith(st *state, keys [][]byte, order []int, cache bool, bgCache *bgBlockCache, fn func(i int, v value, found bool) error) error {
	// Answer what the memtable holds, and queue the rest for the runs.
	// Cost: one O(count) slice bounded by the caller's batch size.
	count := len(order)
	if order == nil {
		count = len(keys)
	}
	queued := make([]int, 0, count)
	for n := range count {
		i := n
		if order != nil {
			i = order[n]
		}
		e, ok := st.unflushed(keys[i])
		if !ok {
			queued = append(queued, i)
			continue
		}
		if err := fn(i, e.val, e.val.kind != valueDeleted); err != nil {
			return err
		}
	}
	if len(queued) == 0 {
		return nil
	}

	// Run inline in key order until a slow storage read occurs, preserving
	// zero-allocation consecutive block hits on warm or small batches.
	var sc *getScratch
	if !cache {
		sc = borrowScratch()
		sc.bgCache = bgCache
		defer func() { returnScratch(sc) }()
	}
	for n, i := range queued {
		start := time.Now()
		v, found, err := db.lookupRuns(st, keys[i], sc)
		if err != nil {
			return err
		}
		if err := fn(i, v, found); err != nil {
			return err
		}

		// Once a lookup hits slow storage and enough keys remain, release the
		// inline scratch pin and group the remaining keys by distinct extent so
		// parallel workers never collide on the same 16 KiB extent.
		if len(queued)-n > 2 && time.Since(start) >= lookupSlow {
			returnScratch(sc)
			sc = nil
			return db.lookupEachSlowGrouped(st, keys, queued[n+1:], cache, bgCache, fn)
		}
	}
	return nil
}

// lookupEachSlowGrouped resolves remaining queued keys through cached filters
// and fence indexes, groups them by distinct (run, off, n) extent, and fans
// out distinct extents across up to lookupInFlight workers so no two workers
// read the same extent concurrently. Keys that miss due to Bloom filter false
// positives advance to their next candidate run in a follow-up round.
func (db *DB) lookupEachSlowGrouped(
	st *state,
	keys [][]byte,
	rem []int,
	cache bool,
	bgCache *bgBlockCache,
	fn func(i int, v value, found bool) error,
) error {
	// Initialize pending cursors for the remaining batch keys.
	// Cost: one O(len(rem)) slice bounded by the caller's batch size.
	pending := make([]lookupPendingKey, len(rem))
	for idx, origIdx := range rem {
		pending[idx] = lookupPendingKey{
			origIdx: origIdx,
			hash:    keyHash(keys[origIdx]),
		}
	}

	// Process rounds until every key is resolved or exhausts all runs.
	levels := st.m.levelSlices()
	for len(pending) > 0 {
		// Map each pending key to its next candidate (runReader, extent ref)
		// using only run bounds, cached Bloom filters, and cached fence indexes.
		// Cost: O(len(pending)) map and slice bounded by batch size.
		groupIdx := make(map[lookupExtentKey]int, len(pending))
		groups := make([]lookupExtentGroup, 0, len(pending))
		for pkIdx := range pending {
			pk := &pending[pkIdx]
			k := keys[pk.origIdx]
			var chosenRR *runReader
			var chosenAt ref
			foundCandidate := false
			for pk.levelIdx < len(levels) && !foundCandidate {
				lv := levels[pk.levelIdx]
				if lv[0].level != 0 {
					// Lower levels have non-overlapping runs: bisect once.
					if pk.runIdx == 0 {
						j := sort.Search(len(lv), func(j int) bool { return bytes.Compare(lv[j].largest, k) >= 0 })
						if j < len(lv) {
							m := &lv[j]
							if bytes.Compare(k, m.smallest) >= 0 && bytes.Compare(k, m.largest) <= 0 {
								rr, at, ok, err := db.resolveRunExtent(m, k, pk.hash)
								if err != nil {
									return err
								}
								if ok {
									chosenRR, chosenAt, foundCandidate = rr, at, true
								}
							}
						}
					}
					pk.levelIdx++
					pk.runIdx = 0
					continue
				}

				// Level 0 runs overlap: scan newest first.
				for pk.runIdx < len(lv) {
					m := &lv[pk.runIdx]
					pk.runIdx++
					if bytes.Compare(k, m.smallest) < 0 || bytes.Compare(k, m.largest) > 0 {
						continue
					}
					rr, at, ok, err := db.resolveRunExtent(m, k, pk.hash)
					if err != nil {
						return err
					}
					if ok {
						chosenRR, chosenAt, foundCandidate = rr, at, true
						break
					}
				}
				if !foundCandidate {
					pk.levelIdx++
					pk.runIdx = 0
				}
			}
			if !foundCandidate {
				if err := fn(pk.origIdx, value{}, false); err != nil {
					return err
				}
				continue
			}

			// Add this key to the unique group for its (run, off, n) extent.
			ek := lookupExtentKey{run: chosenRR.meta.id, off: chosenAt.off, n: chosenAt.n}
			gi, exists := groupIdx[ek]
			if !exists {
				gi = len(groups)
				groupIdx[ek] = gi
				groups = append(groups, lookupExtentGroup{rr: chosenRR, at: chosenAt})
			}
			groups[gi].members = append(groups[gi].members, pkIdx)
		}
		if len(groups) == 0 {
			return nil
		}

		// Read each distinct extent at most once across up to lookupInFlight
		// workers, decoding the block once for all member keys.
		// Cost: O(len(pending)) boolean slice for Bloom false-positive carryover.
		nextMask := make([]bool, len(pending))
		var nextGroup atomic.Int64
		var g errgroup.Group
		runWorker := func() error {
			var sc *getScratch
			if !cache {
				sc = borrowScratch()
				sc.bgCache = bgCache
				defer returnScratch(sc)
			}
			for {
				gi := int(nextGroup.Add(1) - 1)
				if gi >= len(groups) {
					return nil
				}
				grp := &groups[gi]
				bb, err := grp.rr.pointBlock(grp.at, sc)
				if err != nil {
					return err
				}
				blk, err := decodeBlock(bb)
				if err != nil {
					return err
				}
				for _, pkIdx := range grp.members {
					origIdx := pending[pkIdx].origIdx
					v, ok := blk.find(keys[origIdx])
					if ok {
						if err := fn(origIdx, v, v.kind != valueDeleted); err != nil {
							return err
						}
					} else {
						nextMask[pkIdx] = true
					}
				}
			}
		}
		maxWorkers := lookupInFlight
		if !cache {
			maxWorkers = bgLookupInFlight
		}
		workers := min(maxWorkers, len(groups))
		for range workers - 1 {
			g.Go(runWorker)
		}
		err := runWorker()
		if werr := g.Wait(); err == nil {
			err = werr
		}
		if err != nil {
			return err
		}

		// Compact pending to only keys that missed due to Bloom false positives.
		nextPending := pending[:0]
		for pkIdx, keep := range nextMask {
			if keep {
				nextPending = append(nextPending, pending[pkIdx])
			}
		}
		pending = nextPending
	}
	return nil
}
