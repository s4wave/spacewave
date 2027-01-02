//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/identity"
	"github.com/s4wave/spacewave/db/packfile/writer"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// Continuous pack cleaning moves each victim through six states recorded in
// its q/ row: PackRetiring -> Recheck -> Copy -> Registered -> PackQuarantined
// -> Purged. Every bucket request runs in the background request class, at
// most one in flight, paced to one a second with exponential backoff on
// throttle responses, and copy reads stay within the daily byte budget.
//
// Invariants for the delete path:
//  1. A block's copy in pack P is live only when its h row names P (or no
//     other registered non-retiring pack proves it serves the block) and the
//     collector tracks the block. Every other copy is a duplicate.
//  2. Before a pack is purged, every block it holds that the collector tracks
//     has an h row naming another registered pack the bucket holds.
//  3. LocateBlocks and ConfirmDurable never name a pack that is retiring,
//     quarantined or purged.
//  4. The recheck starts only after the retire dwell, so every LocateBlocks
//     hit in the pack had time to become a local copy the collector tracks.
//  5. l/ rows are hints only; the recheck never reads them.
//  6. Every h row naming a purged pack reads as a miss, because pack numbers
//     are never reused.

const (
	// cleanerCopyGap is the widest gap between two live extents in one victim
	// that a range copy spans rather than issuing another range GET.
	cleanerCopyGap = 64 << 10
	// cleanerCopyMaxSpan caps one range GET during victim copy.
	cleanerCopyMaxSpan = 4 << 20
	// smallPackMinCount is the fewest small packs (under 1/8 of the output
	// target) that must accumulate before small-pack compaction merges them.
	smallPackMinCount = 4
)

// isSlowDownError reports whether err is a throttling S3 response (429/503).
func isSlowDownError(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && throttleStatus(se.StatusCode)
}

// paceRequest waits until the cleaner's per-request interval and any active
// SlowDown backoff have elapsed, keeping bucket requests to one in flight and
// at most one a second.
func (c *packCleaner) paceRequest(ctx context.Context) error {
	// Compute how long remains before the next bucket request.
	c.mtx.Lock()
	interval := max(c.minReqInterval, c.reqBackoff)
	wait := time.Until(c.lastReq.Add(interval))
	c.mtx.Unlock()
	if wait > 0 {
		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}

	// Stamp the request time.
	c.mtx.Lock()
	c.lastReq = time.Now()
	c.mtx.Unlock()
	return nil
}

// noteRequestResult updates SlowDown backoff after a bucket request completes.
func (c *packCleaner) noteRequestResult(err error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if isSlowDownError(err) {
		next := max(c.reqBackoff*2, c.minReqInterval*2, 2*time.Second)
		c.reqBackoff = min(next, defaultMaxReqBackoff)
		return
	}
	if err == nil {
		c.reqBackoff = 0
	}
}

// budgetRemaining returns how many copy bytes remain in today's UTC budget.
func (c *packCleaner) budgetRemaining(now time.Time) uint64 {
	// Reset the daily counter on a new UTC day and return remaining bytes.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	day := now.UTC().Unix() / 86400
	if c.copyBudgetDay != day {
		c.copyBudgetDay = day
		c.copyBytesToday = 0
	}
	if c.dailyCopyBudget == 0 {
		return ^uint64(0)
	}
	if c.copyBytesToday >= c.dailyCopyBudget {
		return 0
	}
	return c.dailyCopyBudget - c.copyBytesToday
}

// chargeCopyBytes accounts for bytes read from a victim during copy.
func (c *packCleaner) chargeCopyBytes(now time.Time, n uint64) {
	// Roll over on a new UTC day and add n to daily and cumulative totals.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	day := now.UTC().Unix() / 86400
	if c.copyBudgetDay != day {
		c.copyBudgetDay = day
		c.copyBytesToday = 0
	}
	c.copyBytesToday += n
	c.copiedTotal += n
}

// totalCopiedBytes returns the total victim bytes the cleaner has copied.
func (c *packCleaner) totalCopiedBytes() uint64 {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.copiedTotal
}

// continuousCapable reports whether the store can run continuous cleaning: it
// has a writable index and does not merge tails.
func (s *PackStore) continuousCapable() error {
	if s.index == nil || s.index.readOnly || s.mergeTailBytes != 0 {
		return errNoSweep
	}
	return nil
}

// continuousTick runs one recount step and one continuous cleaning step.
func (s *PackStore) continuousTick(ctx context.Context, live liveFunc, now time.Time) (bool, error) {
	// Ensure the pack table is loaded and recount one pack.
	if err := s.loadEntries(ctx); err != nil {
		return false, err
	}
	res, err := s.recountNext(ctx, live)
	if err != nil {
		return res.seeded, err
	}
	if res.seeded {
		return true, nil
	}

	// Advance the continuous cleaner state machine.
	return false, s.continuousStep(ctx, live, now)
}

// continuousStep advances the continuous cleaner once: purges expired
// quarantined packs, processes retiring packs whose dwell elapsed, and retires
// the next batch of eligible victims.
func (s *PackStore) continuousStep(ctx context.Context, live liveFunc, now time.Time) error {
	// Ensure background request class and a capable store.
	if err := s.continuousCapable(); err != nil {
		return err
	}
	ctx = block.WithBackground(ctx)
	if err := s.loadEntries(ctx); err != nil {
		return err
	}

	// Purge quarantined packs whose retention window passed with no fallback read.
	if err := s.purgeExpiredQuarantined(ctx, now); err != nil {
		return err
	}

	// Process any retiring packs whose retire dwell has elapsed.
	waiting, err := s.processRetiring(ctx, live, now)
	if err != nil {
		return err
	}
	if waiting {
		return nil
	}

	// Retire the next batch of eligible dead-block victims.
	retired, err := s.retireDeadVictims(ctx, now)
	if err != nil || retired {
		return err
	}

	// When root locality regrouping is enabled, regroup the most scattered
	// pack's structure blocks before small-pack compaction merges small packs.
	if GetRootLocality() {
		if err := s.regroupScattered(ctx, live, now); err != nil {
			return err
		}
	}

	// Fall back to small-pack compaction when enough small packs accumulate.
	return s.retireSmallPacks(ctx, now)
}

// retirePacks moves the registered packs ids into PackRetiring under holdMtx,
// persisting their q/ rows before updating in-memory state.
func (s *PackStore) retirePacks(ctx context.Context, ids []string, now time.Time) error {
	// Serialize with other state transitions.
	if err := s.continuousCapable(); err != nil {
		return err
	}
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Filter to packs still registered.
	var move []string
	for _, id := range distinct(ids) {
		if state, ok := s.index.heldState(id); ok && state == PackRegistered {
			move = append(move, id)
		}
	}
	if len(move) == 0 {
		return nil
	}

	// Persist q/ rows, then update in-memory retiring state (staying in main reads).
	ts := now.UnixNano()
	holds := make([]packHold, len(move))
	for i := range holds {
		holds[i] = packHold{state: PackRetiring, since: ts}
	}
	if err := s.index.writeHolds(ctx, move, holds); err != nil {
		return err
	}
	s.index.setHeld(move, PackRetiring)
	return nil
}

// quarantineVictims moves retiring or registered packs to PackQuarantined
// under holdMtx, persisting their q/ rows and moving them to the held manifest.
func (s *PackStore) quarantineVictims(ctx context.Context, ids []string, now time.Time) error {
	// Serialize with other state transitions.
	if err := s.continuousCapable(); err != nil {
		return err
	}
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Choose packs that are registered or retiring.
	var move []string
	for _, id := range distinct(ids) {
		state, ok := s.index.heldState(id)
		if !ok {
			continue
		}
		if state == PackRegistered || state == PackRetiring {
			move = append(move, id)
		}
	}
	if len(move) == 0 {
		return nil
	}

	// Persist q/ rows, then move entries to the held manifest.
	ts := now.UnixNano()
	holds := make([]packHold, len(move))
	for i := range holds {
		holds[i] = packHold{state: PackQuarantined, since: ts}
	}
	if err := s.index.writeHolds(ctx, move, holds); err != nil {
		return err
	}
	s.setHolds(move, PackQuarantined)
	s.le.WithField("packs", len(move)).Info("pack cleaner: quarantined victims")
	return nil
}

// liftAllActive lifts every PackQuarantined and PackRetiring pack back to
// PackRegistered. Called when switching from continuous reclaim back to off.
func (s *PackStore) liftAllActive(ctx context.Context) error {
	// Collect every quarantined and retiring pack.
	if s.index == nil {
		return nil
	}
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	holds, err := s.index.holds(ctx, nil)
	if err != nil {
		return err
	}
	var ids []string
	for _, h := range holds {
		if !h.Absent && (h.State == PackQuarantined || h.State == PackRetiring) {
			ids = append(ids, h.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	// Lift them back to PackRegistered.
	return s.Lift(ctx, ids)
}

// selectVictims chooses up to a coalesced batch of eligible registered packs
// ordered by descending score, stopping once their estimated live bytes reach
// the cleaner's target output size. A fully dead pack is always eligible even
// when the daily copy budget is exhausted.
func (s *PackStore) selectVictims(ctx context.Context, now time.Time) ([]cleanerChoice, error) {
	// Stream l/ rows and collect eligible candidates.
	policy := s.cleaner.policy
	budget := s.cleaner.budgetRemaining(now)
	var candidates []cleanerChoice
	err := s.index.scanLiveRows(ctx, func(id string, row liveRow) {
		if state, known := s.index.heldState(id); !known || state != PackRegistered || s.cleaner.faulted(id) {
			return
		}
		if row.live > 0 && budget == 0 {
			return
		}
		score, ok := policy.score(row, now)
		if ok {
			candidates = append(candidates, cleanerChoice{id: id, score: score, index: row})
		}
	})
	if err != nil || len(candidates) == 0 {
		return nil, err
	}

	// Sort by descending score, with id tie-break for determinism.
	slices.SortFunc(candidates, func(a, b cleanerChoice) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.id, b.id)
	})

	// Pick victims up to targetOutputBytes of estimated live bytes.
	target := s.cleaner.outputTargetBytes
	maxBytes := uint64(s.maxPackBytes) //nolint:gosec // maxPackBytes is positive.
	if target == 0 || target > maxBytes {
		target = maxBytes
	}
	var chosen []cleanerChoice
	var estLive uint64
	for _, cand := range candidates {
		if len(chosen) > 0 && cand.index.live > 0 && estLive+cand.index.liveBytes > target {
			break
		}
		chosen = append(chosen, cand)
		estLive += cand.index.liveBytes
		if estLive >= target {
			break
		}
	}
	return chosen, nil
}

// selectSmallPacks chooses a batch of at least two registered, non-faulted
// small packs (under an eighth of the cleaner's target output size) ordered
// oldest first, up to the target output size, so a store with many small packs
// and no dead blocks compacts through the cleaner.
func (s *PackStore) selectSmallPacks(ctx context.Context, now time.Time) ([]string, error) {
	// Skip small-pack compaction when the daily copy budget is exhausted.
	if s.cleaner.budgetRemaining(now) == 0 {
		return nil, nil
	}
	target := s.cleaner.outputTargetBytes
	maxBytes := uint64(s.maxPackBytes) //nolint:gosec // maxPackBytes is positive.
	if target == 0 || target > maxBytes {
		target = maxBytes
	}
	smallLimit := max(target/8, 1)

	// Stream l/ rows for eligible small packs.
	type smallCand struct {
		id  string
		row liveRow
	}
	policy := s.cleaner.policy
	var cands []smallCand
	err := s.index.scanLiveRows(ctx, func(id string, row liveRow) {
		if row.live == 0 || row.bytes >= smallLimit || now.Sub(time.Unix(row.born, 0)) < policy.minAge {
			return
		}
		if state, known := s.index.heldState(id); !known || state != PackRegistered || s.cleaner.faulted(id) {
			return
		}
		cands = append(cands, smallCand{id: id, row: row})
	})
	if err != nil || len(cands) < smallPackMinCount {
		return nil, err
	}

	// Sort oldest first, then pick packs up to target live bytes.
	slices.SortFunc(cands, func(a, b smallCand) int {
		return cmp.Or(cmp.Compare(a.row.born, b.row.born), cmp.Compare(a.id, b.id))
	})
	var ids []string
	var estLive uint64
	for _, cand := range cands {
		if len(ids) >= 2 && estLive+cand.row.liveBytes > target {
			break
		}
		ids = append(ids, cand.id)
		estLive += cand.row.liveBytes
		if estLive >= target {
			break
		}
	}
	return ids, nil
}

// retireDeadVictims selects the next batch of eligible dead-block victims and
// moves them to PackRetiring. Returns true if any victims were retired.
func (s *PackStore) retireDeadVictims(ctx context.Context, now time.Time) (bool, error) {
	// Select dead-block victims under the current policy and budget.
	victims, err := s.selectVictims(ctx, now)
	if err != nil || len(victims) == 0 {
		return false, err
	}
	ids := make([]string, len(victims))
	for i, v := range victims {
		ids[i] = v.id
	}
	return true, s.retirePacks(ctx, ids, now)
}

// retireSmallPacks selects accumulated small packs and moves them to
// PackRetiring for coalesced compaction through the cleaner.
func (s *PackStore) retireSmallPacks(ctx context.Context, now time.Time) error {
	// Select small packs under 1/8 of the output target.
	small, err := s.selectSmallPacks(ctx, now)
	if err != nil || len(small) == 0 {
		return err
	}
	return s.retirePacks(ctx, small, now)
}

// processRetiring checks all packs in PackRetiring. Packs whose dwell has not
// elapsed remain waiting. Packs whose dwell elapsed are rechecked against live
// (never l/); fully dead packs are quarantined without copying, and live packs
// are copied into coalesced graph-ordered output packs, registered, and then
// quarantined. A pack with a live block that cannot be read stays registered
// and is not tried again, so it stops no other pack's reclaim. Returns true
// when any retiring pack is still waiting on dwell.
func (s *PackStore) processRetiring(ctx context.Context, live liveFunc, now time.Time) (bool, error) {
	// Read all q/ rows and partition retiring packs into ready and waiting.
	holds, err := s.index.holds(ctx, nil)
	if err != nil {
		return false, err
	}
	var ready []string
	waiting := false
	for _, h := range holds {
		if h.Absent || h.State != PackRetiring {
			continue
		}
		if now.Sub(time.Unix(0, h.Since)) < s.cleaner.retireDwell {
			waiting = true
			continue
		}
		ready = append(ready, h.ID)
	}
	if len(ready) == 0 {
		return waiting, nil
	}

	// Recheck each ready victim and collect its live blocks into a coalesced batch.
	var deadVictims []string
	var copyVictims []string
	batch := make(map[string]*block.StoredBlock)
	var batchBytes uint64
	target := s.cleaner.outputTargetBytes
	maxBytes := uint64(s.maxPackBytes) //nolint:gosec // maxPackBytes is positive.
	if target == 0 || target > maxBytes {
		target = maxBytes
	}

	// Prepare the batch flush closure for coalesced output packs.
	flushBatch := func() error {
		// Flush the open batch and reset accumulators.
		if len(batch) == 0 {
			return nil
		}
		if err := s.flushCleanerBatch(ctx, batch, copyVictims, now); err != nil {
			return err
		}
		clear(batch)
		batchBytes = 0
		copyVictims = copyVictims[:0]
		return nil
	}

	// Recheck and copy each ready victim into coalesced output packs.
	for _, id := range ready {
		// Recheck the victim's live blocks against h rows and live.
		liveEntries, totalBytes, liveBytes, err := s.recheckVictim(ctx, id, live)
		var fault *packFault
		if errors.As(err, &fault) {
			s.noteFault(id, err)
			_ = s.Lift(ctx, []string{id})
			continue
		}
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return waiting, err
		}

		// Fully dead victim: quarantine without copying.
		if len(liveEntries) == 0 {
			deadVictims = append(deadVictims, id)
			continue
		}

		// Enforce daily copy budget before reading live blocks.
		if s.cleaner.budgetRemaining(now) == 0 {
			waiting = true
			break
		}

		// Copy live blocks from the victim.
		copied, err := s.copyVictimBlocks(ctx, id, liveEntries, totalBytes, liveBytes, now)
		if errors.As(err, &fault) || errors.Is(err, ErrNotFound) {
			s.cleaner.noteUnreadable(id)
			s.le.WithField("pack", id).WithError(err).Error("pack cleaner: keeping a pack with an unreadable live block")
			_ = s.Lift(ctx, []string{id})
			continue
		}
		if err != nil {
			return waiting, err
		}

		// Flush first if adding this victim would exceed output limits.
		if len(batch) > 0 && (batchBytes+liveBytes > target || len(batch)+len(copied) > int(writer.DefaultMaxBlocksPerPack)) {
			if err := flushBatch(); err != nil {
				return waiting, err
			}
		}

		// Merge copied blocks into the open output batch.
		for k, sb := range copied {
			batch[k] = preferBlock(batch[k], sb)
		}
		batchBytes += liveBytes
		copyVictims = append(copyVictims, id)

		// Flush when the output batch reaches target size or block cap.
		if batchBytes >= target || len(batch) >= int(writer.DefaultMaxBlocksPerPack) {
			if err := flushBatch(); err != nil {
				return waiting, err
			}
		}
	}

	// Quarantine fully dead victims without writing any output pack.
	if len(deadVictims) > 0 {
		if err := s.quarantineVictims(ctx, deadVictims, now); err != nil {
			return waiting, err
		}
	}

	// Flush any remaining copied blocks and quarantine their victims.
	if err := flushBatch(); err != nil {
		return waiting, err
	}
	return waiting, nil
}

// recheckVictim reads victim id's index tail and returns the entries that are
// live according to the collector and not already served by another registered
// non-retiring pack. Never reads l/ rows.
func (s *PackStore) recheckVictim(ctx context.Context, id string, live liveFunc) ([]*kvfile.IndexEntry, uint64, uint64, error) {
	// Look up the pack's number and entry.
	x := s.index
	num, ok := x.packNum(id)
	if !ok {
		return nil, 0, 0, ErrNotFound
	}
	entry, err := x.readEntry(ctx, id)
	if err != nil {
		return nil, 0, 0, err
	}
	if entry == nil {
		return nil, 0, 0, ErrNotFound
	}

	// Read its index tail locally, or paced from the bucket.
	tail, found, err := x.Get(ctx, id)
	if err != nil {
		return nil, 0, 0, err
	}
	if !found {
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return nil, 0, 0, err
		}
		tail, _, err = s.readTail(ctx, entry, true)
		s.cleaner.noteRequestResult(err)
		if err != nil {
			return nil, 0, 0, s.asFault(ctx, err)
		}
	}

	// Prepare batch state and closure to filter live entries against h rows and live.
	var liveEntries []*kvfile.IndexEntry
	var totalBytes, liveBytes uint64
	var batch []*kvfile.IndexEntry
	var checkErr error
	flush := func() error {
		// Filter one batch and append surviving entries.
		kept, bytesKept, err := x.filterLiveEntries(ctx, num, batch, live)
		liveEntries = append(liveEntries, kept...)
		liveBytes += bytesKept
		batch = batch[:0]
		checkErr = err
		return err
	}

	// Scan the tail in indexScanBatchKeys slices.
	err = packfile.ScanIndexTail(tail, entry.GetSizeBytes(), func(ie *kvfile.IndexEntry) error {
		totalBytes += ie.GetSize()
		batch = append(batch, ie)
		if len(batch) == indexScanBatchKeys {
			return flush()
		}
		return nil
	})
	if err == nil && len(batch) > 0 {
		err = flush()
	}
	if err != nil {
		if checkErr == nil {
			err = s.asFault(ctx, err)
		}
		return nil, 0, 0, errors.Wrap(err, "recheck victim "+id)
	}
	return liveEntries, totalBytes, liveBytes, nil
}

// filterLiveEntries returns the subset of entries that are not served by
// another registered non-retiring pack and that live reports tracked.
func (x *packIndex) filterLiveEntries(ctx context.Context, num uint32, entries []*kvfile.IndexEntry, live liveFunc) ([]*kvfile.IndexEntry, uint64, error) {
	// Parse block keys into refs.
	refs := make([]*block.BlockRef, len(entries))
	for i, ie := range entries {
		h, err := packfile.ParseBlockKey(ie.GetKey())
		if err != nil {
			return nil, 0, err
		}
		refs[i] = block.NewBlockRef(h)
	}

	// Skip blocks already served by another registered non-retiring pack.
	served := make([]bool, len(entries))
	err := x.readRows(ctx, refs, func(i int, v hashValue) {
		served[i] = x.servedElsewhere(v.num, num)
	})
	if err != nil {
		return nil, 0, err
	}
	var ask []*block.BlockRef
	var askIdx []int
	for i, ref := range refs {
		if !served[i] {
			ask = append(ask, ref)
			askIdx = append(askIdx, i)
		}
	}
	if len(ask) == 0 {
		return nil, 0, nil
	}

	// Ask the collector which remaining blocks are tracked.
	alive, err := live(ctx, ask)
	if err != nil {
		return nil, 0, err
	}
	if len(alive) != len(ask) {
		return nil, 0, errors.Errorf("live returned %d results for %d blocks", len(alive), len(ask))
	}
	var kept []*kvfile.IndexEntry
	var keptBytes uint64
	for i, ok := range alive {
		if ok {
			ie := entries[askIdx[i]]
			kept = append(kept, ie)
			keptBytes += ie.GetSize()
		}
	}
	return kept, keptBytes, nil
}

// copyVictimBlocks reads the liveEntries of victim id from the bucket, using a
// single whole-pack read when more than half the pack is live and coalesced
// range reads otherwise. Every read is paced and charged to the daily budget.
func (s *PackStore) copyVictimBlocks(
	ctx context.Context,
	id string,
	liveEntries []*kvfile.IndexEntry,
	totalBytes, liveBytes uint64,
	now time.Time,
) (map[string]*block.StoredBlock, error) {
	// Sort entries by packfile offset so range coalescing is linear.
	sorted := slices.Clone(liveEntries)
	slices.SortFunc(sorted, func(a, b *kvfile.IndexEntry) int {
		return cmp.Compare(a.GetOffset(), b.GetOffset())
	})
	key := s.prefix + packDir + id
	out := make(map[string]*block.StoredBlock, len(sorted))

	// Whole-pack read when more than half of the pack's value bytes are live.
	if liveBytes*2 > totalBytes {
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return nil, err
		}
		body, err := s.client.GetObject(ctx, s.bucket, key)
		s.cleaner.noteRequestResult(err)
		if err != nil {
			return nil, errors.Wrap(err, "read victim pack "+id)
		}
		raw, err := io.ReadAll(body)
		_ = body.Close()
		s.reads.downloaded(readWhole, len(raw))
		if err != nil {
			return nil, errors.Wrap(err, "read victim pack body "+id)
		}
		s.cleaner.chargeCopyBytes(now, uint64(len(raw)))
		for _, ie := range sorted {
			if err := decodeVictimEntry(raw, 0, ie, out); err != nil {
				return nil, &packFault{err: err}
			}
		}
		return out, nil
	}

	// Range reads for sparse victims, coalescing gaps up to cleanerCopyGap.
	for i := 0; i < len(sorted); {
		spanStart := sorted[i].GetOffset()
		spanEnd := spanStart + sorted[i].GetSize()
		j := i + 1
		for j < len(sorted) {
			nextStart := sorted[j].GetOffset()
			nextEnd := nextStart + sorted[j].GetSize()
			if nextStart > spanEnd+cleanerCopyGap || nextEnd-spanStart > cleanerCopyMaxSpan {
				break
			}
			if nextEnd > spanEnd {
				spanEnd = nextEnd
			}
			j++
		}

		if err := s.cleaner.paceRequest(ctx); err != nil {
			return nil, err
		}
		spanLen := int(spanEnd - spanStart)                                                //nolint:gosec // bounded by cleanerCopyMaxSpan.
		raw, err := s.client.GetObjectRange(ctx, s.bucket, key, int64(spanStart), spanLen) //nolint:gosec // offset fits int64.
		s.cleaner.noteRequestResult(err)
		s.reads.downloaded(readExtent, len(raw))
		if err != nil {
			return nil, errors.Wrap(err, "range read victim pack "+id)
		}
		s.cleaner.chargeCopyBytes(now, uint64(len(raw)))
		for k := i; k < j; k++ {
			if err := decodeVictimEntry(raw, spanStart, sorted[k], out); err != nil {
				return nil, &packFault{err: err}
			}
		}
		i = j
	}
	return out, nil
}

// decodeVictimEntry slices ie from raw (which starts at baseOffset in the
// packfile), decodes it, verifies its hash, and stores it in out.
func decodeVictimEntry(raw []byte, baseOffset uint64, ie *kvfile.IndexEntry, out map[string]*block.StoredBlock) error {
	// Bounds-check the slice inside raw.
	rel := ie.GetOffset() - baseOffset
	end := rel + ie.GetSize()
	if ie.GetOffset() < baseOffset || end > uint64(len(raw)) {
		return errors.Errorf("victim entry at %d+%d outside buffer %d+%d", ie.GetOffset(), ie.GetSize(), baseOffset, len(raw))
	}

	// Decode and verify the block bytes against its hash.
	h, err := packfile.ParseBlockKey(ie.GetKey())
	if err != nil {
		return err
	}
	stored, err := block.DecodeBlockObject(raw[rel:end])
	if err != nil {
		return &block.CorruptError{Ref: block.NewBlockRef(h)}
	}
	if err := block.VerifyRead(block.NewBlockRef(h), stored.Data, ""); err != nil {
		return err
	}
	k := string(ie.GetKey())
	out[k] = preferBlock(out[k], stored)
	return nil
}

// flushCleanerBatch writes batch into one or more graph-ordered output packs
// through writer.PackGraph, registers them, and quarantines victims.
func (s *PackStore) flushCleanerBatch(ctx context.Context, batch map[string]*block.StoredBlock, victims []string, now time.Time) error {
	// Sort keys for deterministic iteration into writer.PackGraph.
	keys := slices.Sorted(maps.Keys(batch))
	if len(keys) == 0 {
		return nil
	}

	// Write output pack(s) bounded by maxPackBytes and DefaultMaxBlocksPerPack.
	i := 0
	for i < len(keys) {
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return err
		}
		entry, nextIdx, err := s.writeGraphPack(ctx, keys, batch, i)
		s.cleaner.noteRequestResult(err)
		if err != nil {
			return errors.Wrap(err, "pack cleaner: write output pack")
		}
		if entry != nil {
			s.published(entry)
		}
		i = nextIdx
	}

	// Quarantine the victims now that every live block is registered in the new pack(s).
	return s.quarantineVictims(ctx, victims, now)
}

// writeGraphPack packs keys[start:] through writer.PackGraph up to
// s.maxPackBytes and writer.DefaultMaxBlocksPerPack, uploads and registers the
// pack, and returns the entry and next unconsumed key index.
func (s *PackStore) writeGraphPack(
	ctx context.Context,
	keys []string,
	batch map[string]*block.StoredBlock,
	start int,
) (*packfile.PackfileEntry, int, error) {
	// Select a slice that fits comfortably within s.maxPackBytes.
	headroom := min(int64(64<<10), s.maxPackBytes/8)
	limit := s.maxPackBytes - headroom
	var estBytes int64
	end := start
	for end < len(keys) && end-start < int(writer.DefaultMaxBlocksPerPack) {
		sb := batch[keys[end]]
		blockEst := int64(len(sb.Data)) + int64(len(sb.Refs)*48) + 256
		if end > start && estBytes+blockEst > limit {
			break
		}
		estBytes += blockEst
		end++
	}

	// Pack the selected blocks in graph order through writer.PackGraph.
	var buf bytes.Buffer
	var packKeys [][]byte
	idx := start
	result, err := writer.PackGraph(&buf, func() (*hash.Hash, *block.StoredBlock, error) {
		// Yield the next block in slice order, recording its index key.
		if idx == end {
			return nil, nil, nil
		}
		k := keys[idx]
		idx++
		h, err := packfile.ParseBlockKey([]byte(k))
		if err != nil {
			return nil, nil, err
		}
		if s.index != nil {
			packKeys = append(packKeys, packfile.BlockKey(h))
		}
		return h, batch[k], nil
	})
	if err != nil {
		return nil, start, err
	}
	if result.BlockCount == 0 {
		return nil, end, nil
	}
	if int64(buf.Len()) > s.maxPackBytes {
		return nil, start, errors.Errorf("cleaner packfile of %d bytes exceeds the %d byte limit", buf.Len(), s.maxPackBytes)
	}

	// Upload and register the new packfile.
	entry := &packfile.PackfileEntry{
		Id:                 identity.NewPackID(),
		BloomFilter:        result.BloomFilter,
		BloomFormatVersion: packfile.BloomFormatVersionV1,
		BlockCount:         result.BlockCount,
		SizeBytes:          result.BytesWritten,
		CreatedAt:          timestamppb.New(time.Now().UTC()),
	}
	if err := s.publishPack(ctx, entry, buf.Bytes(), packKeys); err != nil {
		return nil, start, err
	}
	return entry, end, nil
}

// purgeExpiredQuarantined deletes every PackQuarantined pack whose retention
// window has passed with no fallback read: moves it to PackTrashing under
// holdMtx, deletes its entry and packfile objects from the bucket, and removes
// its index rows while leaving its pack number un-reused.
func (s *PackStore) purgeExpiredQuarantined(ctx context.Context, now time.Time) error {
	// Find quarantined packs past retention with no fallback read.
	holds, err := s.index.holds(ctx, nil)
	if err != nil {
		return err
	}
	for _, h := range holds {
		if h.Absent || h.Event != 0 {
			continue
		}
		switch h.State {
		case PackQuarantined:
			if now.Sub(time.Unix(0, h.Since)) < s.cleaner.purgeRetention {
				continue
			}
		case PackTrashing:
			// Resume a purge interrupted after transitioning to PackTrashing.
		default:
			continue
		}
		if err := s.purgeQuarantinedPack(ctx, h.ID, now); err != nil {
			return err
		}
	}
	return nil
}

// purgeQuarantinedPack transitions a single quarantined pack to PackTrashing,
// deletes its entry and packfile objects from the bucket, and removes it from
// the index and held manifest.
func (s *PackStore) purgeQuarantinedPack(ctx context.Context, id string, now time.Time) error {
	// Transition to PackTrashing under holdMtx after rechecking no fallback read happened.
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	state, ok := s.index.heldState(id)
	if !ok || (state != PackQuarantined && state != PackTrashing) {
		release()
		return nil
	}
	hold, _, err := s.index.readHold(ctx, id)
	if err != nil || hold.event != 0 {
		release()
		return err
	}
	if state == PackQuarantined {
		if err := s.index.writeHolds(ctx, []string{id}, []packHold{{state: PackTrashing, since: now.UnixNano()}}); err != nil {
			release()
			return err
		}
		s.setHolds([]string{id}, PackTrashing)
	}
	release()

	// Delete the entry first, then the packfile, paced in the background class.
	for _, key := range []string{EntryObjectKey(s.prefix, id), PackObjectKey(s.prefix, id)} {
		if err := s.cleaner.paceRequest(ctx); err != nil {
			return err
		}
		err := s.client.DeleteObject(ctx, s.bucket, key)
		s.cleaner.noteRequestResult(err)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return errors.Wrap(err, "purge pack object "+key)
		}
	}

	// Drop the pack's e/, p/, t/, q/, and l/ rows and remove from the held manifest.
	release, err = s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := s.index.remove(ctx, []string{id}); err != nil {
		return err
	}
	s.updateEntries(nil, []string{id})
	s.le.WithFields(logrus.Fields{"pack": id}).Info("pack cleaner: purged expired quarantined pack")
	return nil
}
