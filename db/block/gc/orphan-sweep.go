package block_gc

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

const (
	// orphanScanSteps bounds the live and deleted keys ScanUnlistedBlockPage
	// steps in one snapshot so dense tombstone runs stay bounded.
	orphanScanSteps = 4096
	// orphanWaitingDeleteLimit bounds orphan deletes per slice while a
	// foreground writer waits on the store.
	orphanWaitingDeleteLimit = 16
	// orphanUpLogMaxPages is the largest unnetted kindUpLog tail
	// orphanSweepSlice inspects inline via GetBatch before deferring to
	// netStep, avoiding livelock under steady foreground writes.
	orphanUpLogMaxPages = 16
)

// BlockPage is one bounded page of unlisted stored blocks returned by
// BlockPageScanner.ScanUnlistedBlockPage.
type BlockPage struct {
	// Refs holds the raw stored blocks in this page that lacked kindChildren
	// in the snapshot.
	Refs []*block.BlockRef
	// Last is the raw key of the last entry examined in this page, for
	// resuming the next page.
	Last []byte
	// Full reports that more entries may follow Last under the block prefix.
	Full bool
	// Skipped reports that an unparseable live key under the block prefix was
	// passed over, so the caller must not stamp kindOrphansClear.
	Skipped bool
	// Unsupported reports that the store cannot scan raw block records (for
	// example a BlockDomain), so the caller must stop without stamping
	// kindOrphansClear.
	Unsupported bool
}

// BlockPageScanner is implemented by a Store that can scan raw stored block
// records (h/) incrementally in key order, filtering against kindChildren in
// the same read snapshot so Collector.sweepOrphans can delete pre-format-7
// listless orphan blocks after a Volume settles without holding the writer on
// clean pages or traversing unbounded tombstone runs.
type BlockPageScanner interface {
	// ScanUnlistedBlockPage steps up to stepLimit live or deleted keys under
	// the block prefix strictly after after (nil for the start) in one read
	// snapshot, stopping early once candidateLimit unlisted blocks are found.
	ScanUnlistedBlockPage(ctx context.Context, after []byte, stepLimit, candidateLimit int) (BlockPage, error)
}

// sweepOrphans incrementally scans raw stored blocks on a GENERATION_SETTLED,
// ADOPTION_ADOPTED Volume once Grace has passed and deletes any block lacking
// both a child list (kindChildren) and any live holder count, unnetted up-log
// reference, or classification record (kindHole/kindPending/kindPeer),
// following the protocol OrphanSweep.tla checks.
//
// Clean pages of listed blocks issue zero write transactions. Under steady
// foreground writes, orphanSweepSlice inspects up to orphanUpLogMaxPages
// unnetted kindUpLog pages inline via GetBatch instead of aborting on
// upCursor != upHead, preventing livelock. Once a full pass reaches the end
// without skipping any unlisted or unparseable block and kindAddRev still
// matches the revision captured at scan start, it stamps kindOrphansClear.
func (c *Collector) sweepOrphans(
	ctx context.Context,
	state *LivenessState,
	orphansClear bool,
	addRev uint64,
	past func() bool,
	res *CollectResult,
) (bool, error) {
	// Require a page scanner, an adopted Settled Volume past Grace, and an
	// uncompleted orphan scan.
	scanner, ok := c.store.(BlockPageScanner)
	if !ok || orphansClear || !c.freeable(state) || state.GetGeneration() != Generation_GENERATION_SETTLED {
		if orphansClear {
			c.resetOrphanScan()
		}
		return false, nil
	}

	// Reset the scan cursor whenever adoption identity or addRev moved at the
	// start of a pass.
	if c.orphanFrom == nil || c.orphanAdoptAt != state.GetAdoptAtUnixMilli() || c.orphanAdoptRun != state.GetAdoptionRun() || c.orphanAddRev != addRev {
		c.orphanFrom, c.orphanSkipped = nil, false
		c.orphanAdoptAt = state.GetAdoptAtUnixMilli()
		c.orphanAdoptRun = state.GetAdoptionRun()
		c.orphanAddRev = addRev
	}

	// Scan pages of raw stored blocks until past, a waiting writer, a large
	// unnetted up-log backlog, or the end of the block prefix.
	ran := false
	for {
		if ran && ((past != nil && past()) || c.waiting()) {
			return true, nil
		}
		candLimit := c.share(sliceFrees)
		if c.waiting() {
			candLimit = min(candLimit, orphanWaitingDeleteLimit)
		}
		page, err := scanner.ScanUnlistedBlockPage(ctx, c.orphanFrom, orphanScanSteps, candLimit)
		if err != nil {
			return false, err
		}
		if page.Unsupported {
			c.resetOrphanScan()
			return false, nil
		}
		if page.Skipped {
			c.orphanSkipped = true
		}

		// Skip opening a write transaction on clean pages when more pages
		// follow, or at the end when skipped entries prevent stamping clear.
		if len(page.Refs) == 0 && page.Full {
			c.orphanFrom = page.Last
			ran = true
			continue
		}
		if len(page.Refs) == 0 && !page.Full && c.orphanSkipped {
			c.resetOrphanScan()
			return false, nil
		}

		// Commit one verified orphan-delete or completion slice.
		more, done, err := c.orphanSweepSlice(ctx, page.Refs, page.Last, page.Full, res)
		if err != nil || more || done {
			return more, err
		}
		ran = true
	}
}

// resetOrphanScan clears the in-memory cursor of the Settled orphan sweep.
func (c *Collector) resetOrphanScan() {
	c.orphanFrom, c.orphanAdoptAt, c.orphanAdoptRun, c.orphanAddRev, c.orphanSkipped = nil, 0, "", 0, false
}

// orphanSweepSlice commits one bounded orphan-delete or completion slice under
// c.update, returning whether the pass must stop with work remaining (more),
// whether the sweep ended for this pass (done), or an error.
func (c *Collector) orphanSweepSlice(
	ctx context.Context,
	candidates []*block.BlockRef,
	last []byte,
	full bool,
	res *CollectResult,
) (more, done bool, err error) {
	// Run the verified check-and-delete inside one short write transaction.
	var needNet, stop, skippedAny, finished bool
	var swept uint64
	err = c.update(ctx, func(rec *Records, blocks block.StoreOps) error {
		// Reset per-attempt outputs and re-verify generation, grace, adoption
		// identity, and recount state.
		needNet, stop, skippedAny, finished, swept = false, false, false, false, 0
		st, err := rec.GetState(ctx)
		if err != nil || !c.freeable(st) || st.GetGeneration() != Generation_GENERATION_SETTLED {
			stop = err == nil
			return err
		}
		if st.GetAdoptAtUnixMilli() != c.orphanAdoptAt || st.GetAdoptionRun() != c.orphanAdoptRun {
			stop = true
			return nil
		}
		if recount, err := rec.recountOwed(ctx); err != nil || recount {
			stop = err == nil
			return err
		}

		// Check and delete verified unlisted orphans when this page has any.
		if len(candidates) != 0 {
			var err error
			swept, skippedAny, needNet, err = deleteVerifiedOrphans(ctx, rec, blocks, st, candidates)
			if err != nil || needNet {
				return err
			}
		}

		// Stamp kindOrphansClear only when the full pass reached the end
		// without skipping any unlisted block and addRev still matches the
		// revision captured when the scan began.
		if !full {
			finished = true
			if !c.orphanSkipped && !skippedAny {
				rev, err := rec.addRev(ctx)
				if err != nil {
					return err
				}
				if rev == c.orphanAddRev {
					return rec.tx.Set(ctx, rec.key(kindOrphansClear), nil)
				}
			}
		}
		return nil
	})
	if err != nil {
		return false, false, err
	}
	if stop {
		c.resetOrphanScan()
		return false, true, nil
	}
	if needNet {
		return true, false, nil
	}

	// Record swept count and advance or reset the cursor.
	res.Swept += swept
	if skippedAny {
		c.orphanSkipped = true
	}
	if finished {
		c.resetOrphanScan()
		return false, true, nil
	}
	c.orphanFrom = last
	return false, false, nil
}

// deleteVerifiedOrphans checks every candidate inside an active Settled write
// transaction against kindUpLog, kindChildren, kindCount, kindHole,
// kindPending, kindPeer, and raw block existence, deleting only provably
// unreachable listless orphans.
func deleteVerifiedOrphans(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	st *LivenessState,
	candidates []*block.BlockRef,
) (swept uint64, skippedAny, needNet bool, err error) {
	// Read child lists and holder counts in parallel batches.
	keys := make([][]byte, len(candidates))
	childKeys := make([][]byte, len(candidates))
	countKeys := make([][]byte, len(candidates))
	for i, ref := range candidates {
		keys[i] = BlockKey(ref)
		childKeys[i] = rec.key(kindChildren, keys[i])
		countKeys[i] = rec.key(kindCount, keys[i])
	}
	listed, err := kvtx.ExistsBatch(ctx, rec.tx, childKeys)
	if err != nil {
		return 0, false, false, err
	}
	counts, hasCount, err := kvtx.GetBatch(ctx, rec.tx, countKeys)
	if err != nil {
		return 0, false, false, err
	}

	// Read hole, pending, and peer classification markers when applicable.
	classified, err := batchClassified(ctx, rec, keys)
	if err != nil {
		return 0, false, false, err
	}

	// Partition candidates into removable orphans vs skipped blocks before
	// checking the unnetted up log.
	type removable struct {
		ref       *block.BlockRef
		key       []byte
		clearZero bool
		zeroRipe  uint64
	}
	var toRemove []removable
	upCursor := st.GetUpCursor()
	for i, ref := range candidates {
		if listed[i] {
			continue
		}
		if classified[i] {
			skippedAny = true
			continue
		}
		var clearZero bool
		var zeroRipe uint64
		if hasCount[i] {
			if ripe, ok := decodeRevokeRecord(counts[i]); ok {
				if ripe > upCursor {
					skippedAny = true
					continue
				}
				clearZero, zeroRipe = true, ripe
			} else {
				holders, ripe, err := decodeHolders(counts[i])
				if err != nil {
					return 0, false, false, err
				}
				if holders > 0 || ripe > upCursor {
					skippedAny = true
					continue
				}
				clearZero, zeroRipe = true, ripe
			}
		}
		toRemove = append(toRemove, removable{ref: ref, key: keys[i], clearZero: clearZero, zeroRipe: zeroRipe})
	}
	if len(toRemove) == 0 {
		return 0, skippedAny, false, nil
	}

	// Inspect up to orphanUpLogMaxPages unnetted up-log pages inline against
	// the small removable set so steady foreground writes never livelock or
	// allocate a map proportional to the up log inside the writer lock.
	want := make(map[string]struct{}, len(toRemove))
	for _, item := range toRemove {
		want[string(item.key)] = struct{}{}
	}
	matchedUps, needNet, err := matchUnnettedUps(ctx, rec, st, want)
	if err != nil || needNet {
		return 0, false, needNet, err
	}
	filtered := toRemove[:0]
	removeRefs := make([]*block.BlockRef, 0, len(toRemove))
	for _, item := range toRemove {
		if _, inUp := matchedUps[string(item.key)]; inUp {
			skippedAny = true
			continue
		}
		filtered = append(filtered, item)
		removeRefs = append(removeRefs, item.ref)
	}
	if len(filtered) == 0 {
		return 0, skippedAny, false, nil
	}

	// Confirm raw bytes still exist before deleting so already-removed blocks
	// neither write redundant tombstones nor inflate Swept.
	present, err := blocks.GetBlockExistsBatch(ctx, removeRefs)
	if err != nil {
		return 0, false, false, err
	}
	for i, item := range filtered {
		if !present[i] {
			continue
		}
		if err := blocks.RmBlock(ctx, item.ref); err != nil {
			return 0, false, false, err
		}
		if item.clearZero {
			if err := rec.tx.Delete(ctx, rec.key(kindCount, item.key)); err != nil {
				return 0, false, false, err
			}
			if err := rec.tx.Delete(ctx, rec.queueKey(item.zeroRipe, item.key)); err != nil {
				return 0, false, false, err
			}
		}
		if rec.HeldFormat() {
			if err := rec.tx.Delete(ctx, rec.key(kindForeign, item.key)); err != nil {
				return 0, false, false, err
			}
		}
		swept++
	}
	return swept, skippedAny, false, nil
}

// matchUnnettedUps reads the unnetted kindUpLog pages [upCursor, upHead) via
// GetBatch when at most orphanUpLogMaxPages pages are pending and returns the
// subset of want named in those pages, or reports needNet when a larger
// backlog should be drained by netStep first.
func matchUnnettedUps(ctx context.Context, rec *Records, st *LivenessState, want map[string]struct{}) (map[string]struct{}, bool, error) {
	// Check the unnetted up-log gap.
	upHead, err := rec.upHead(ctx, st)
	if err != nil {
		return nil, false, err
	}
	upCursor := st.GetUpCursor()
	if upHead <= upCursor {
		return nil, false, nil
	}
	diff := upHead - upCursor
	if diff > orphanUpLogMaxPages {
		return nil, true, nil
	}

	// Read the pending up pages in one batch and probe want without allocating
	// strings for unrelated up-log keys.
	upKeys := make([][]byte, diff)
	for i := range diff {
		upKeys[i] = rec.upKey(upCursor + i)
	}
	pages, found, err := kvtx.GetBatch(ctx, rec.tx, upKeys)
	if err != nil {
		return nil, false, err
	}
	var matched map[string]struct{}
	for i, ok := range found {
		if !ok {
			continue
		}
		for packed := pages[i]; len(packed) != 0; {
			key, valid := nextBlockKey(packed)
			if !valid {
				return nil, false, errBadBlockKey
			}
			if _, hit := want[string(key)]; hit {
				if matched == nil {
					matched = make(map[string]struct{})
				}
				matched[string(key)] = struct{}{}
			}
			packed = packed[len(key):]
		}
	}
	return matched, false, nil
}

// batchClassified reports whether each block key carries a kindHole,
// kindPending, or kindPeer record, using batched existence checks.
func batchClassified(ctx context.Context, rec *Records, keys [][]byte) ([]bool, error) {
	// Check kindHole only while holes may exist.
	classified := make([]bool, len(keys))
	holesOpen, err := rec.holesOpen(ctx)
	if err != nil {
		return nil, err
	}
	if holesOpen {
		holeKeys := make([][]byte, len(keys))
		for i, key := range keys {
			holeKeys[i] = rec.key(kindHole, key)
		}
		hasHole, err := kvtx.ExistsBatch(ctx, rec.tx, holeKeys)
		if err != nil {
			return nil, err
		}
		copy(classified, hasHole)
	}

	// Build the pending and peer key batches on format 13 stores.
	if !rec.HeldFormat() {
		return classified, nil
	}
	pendingKeys := make([][]byte, len(keys))
	peerKeys := make([][]byte, len(keys))
	for i, key := range keys {
		pendingKeys[i] = rec.key(kindPending, key)
		peerKeys[i] = rec.key(kindPeer, key)
	}

	// Query both format 13 marker kinds in parallel batches and merge results.
	hasPending, err := kvtx.ExistsBatch(ctx, rec.tx, pendingKeys)
	if err != nil {
		return nil, err
	}
	hasPeer, err := kvtx.ExistsBatch(ctx, rec.tx, peerKeys)
	if err != nil {
		return nil, err
	}
	for i := range keys {
		classified[i] = classified[i] || hasPending[i] || hasPeer[i]
	}
	return classified, nil
}
