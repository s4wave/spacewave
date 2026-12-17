package block_gc

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// AuditResult is a comparison of what the named roots reach with what the
// collector would keep. The audit frees nothing, and it records the holes it
// finds.
type AuditResult struct {
	// Mark is what the walk from the roots reached.
	Mark *Mark
	// Stored counts the stored blocks, which have a child list.
	Stored uint64
	// Leaked counts the stored blocks no root reaches that have holders and
	// that the paged release in progress does not reference. After a pass
	// that left nothing to do, that is garbage a hole, a put outside a
	// batch or a lost release keeps. Leaked also counts the children of
	// blocks at zero not freed yet, and while down pages wait to net, the
	// blocks they release.
	Leaked uint64
	// LiveQueued counts the blocks a root reaches that the collector would
	// free now: at zero, queued at a ripe sequence the up cursor passed, in
	// an adopted Volume with no paged release in progress. Any is an error in
	// the counts.
	LiveQueued uint64
	// LiveQueuedSample lists up to sampleSize of those blocks.
	LiveQueuedSample []*block.BlockRef
	// Undercount counts the stored blocks whose netted holders, with the
	// logs not netted yet, are fewer than the roots, child lists and
	// release in progress that reference them, such as a hole put again
	// before an audit recorded it. Each may be freed while a root still
	// reaches it.
	Undercount uint64
	// UndercountSample lists up to sampleSize of those blocks.
	UndercountSample []*block.BlockRef
	// Holes counts the holes under a live root this audit recorded.
	Holes uint64
	// HoleRefs lists every absent block a holder references that is not
	// owed: held and lapsed, recorded by this audit or an earlier one. A
	// rehearsal compares it with a baseline audit's by identity.
	HoleRefs []*block.BlockRef
	// Owed counts the absent blocks a holder references that the settle
	// front owes a read, as owedRead describes, for which the audit records
	// no hole. Neither the front entry nor the count records whether a list
	// gained the block from a decode or from a named reference, so the
	// count does not split by source.
	Owed uint64
	// OwedRefs lists every block Owed counts.
	OwedRefs []*block.BlockRef
	// ForeignRefs lists every absent block a holder references that the
	// records of a format 13 store track as a held-only child never born
	// on this Volume, and the settle front does not owe. It is no hole.
	ForeignRefs []*block.BlockRef
	// PeerRefs lists every such block the records track as held by a peer,
	// which a fill or a read through still owes.
	PeerRefs []*block.BlockRef
	// PendingRefs lists every such block the records track as declared
	// pending by a parent-first writer that has not put it yet.
	PendingRefs []*block.BlockRef
	// LapsedHoles counts the recorded holes that only roots whose lease
	// lapsed reach, as Mark.LapsedRefs describes. Holes counts them too.
	// Such a hole references nothing a World or a live reader refers to,
	// but the audit records it all the same, since an extra holder is the
	// safe side.
	LapsedHoles uint64
	// Unlisted counts the blocks whose bytes the Volume holds without a child
	// list that no root reaches: garbage nothing frees, since only a block
	// with a list is stored for the collector.
	Unlisted uint64
	// UnlistedSample lists up to sampleSize of those blocks.
	UnlistedSample []*block.BlockRef
}

// Audit walks}

// Audit walks from the named roots of the Volume in one snapshot and compares
// the walk with the counts and the free queue, as AuditResult describes. It
// then records each hole it reached that no record references yet, restoring
// its count from the holders the snapshot gave it, so a later put of the hole
// counts it as stored, as Land describes. It keeps the reached set and a
// holder count per named block in memory, so it suits a copy host. now
// splits the roots whose lease lapsed from the held ones, as Reachable
// describes. With record unset it writes nothing, for a store opened
// read-only, and Holes stays zero.
func Audit(ctx context.Context, store AdoptStore, now time.Time, record bool) (AuditResult, error) {
	// Read the snapshot: the walk, the holders, the stored blocks and what
	// each hole's count lacks.
	var res AuditResult
	var holes []holeCount
	err := store.View(ctx, func(rec *Records) error {
		// Walk from the roots, and count each block's holders.
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		mark, err := Reachable(ctx, rec, now, store.BlockStored)
		if err != nil {
			return err
		}
		res.Mark = mark

		// Tally holders and, on format 13 stores, collect namers for absent blocks.
		var absentSet map[string]struct{}
		if rec.HeldFormat() && (len(mark.AbsentRefs) != 0 || len(mark.LapsedRefs) != 0) {
			absentSet = make(map[string]struct{}, len(mark.AbsentRefs)+len(mark.LapsedRefs))
			for _, ref := range mark.AbsentRefs {
				absentSet[string(BlockKey(ref))] = struct{}{}
			}
			for _, ref := range mark.LapsedRefs {
				absentSet[string(BlockKey(ref))] = struct{}{}
			}
		}
		tally, namers, err := tallyHolders(ctx, rec, state, absentSet)
		if err != nil {
			return err
		}

		// Read what the logs not netted yet do to each block, and whether the
		// collector may free.
		delta, err := logTail(ctx, rec, state)
		if err != nil {
			return err
		}
		frees := state.GetAdoption() == Adoption_ADOPTION_ADOPTED && state.GetRelease().SizeVT() == 0 && !state.Reviving()

		// Compare each stored block's liveness with the queue, and its count
		// once the Volume keeps counts.
		// An unpark of a released park leaves its children short of its
		// list's holders until the recount it owes or its paged revive
		// finishes, so the counts compare only once that ran.
		counted := tally
		owed, err := rec.recountOwed(ctx)
		if err != nil {
			return err
		}
		if state.GetAdoption() != Adoption_ADOPTION_ADOPTED || owed || state.Reviving() {
			counted = nil
		}
		releasing := newReleaseCursor(rec, state.GetRelease())
		err = rec.ScanChildren(ctx, func(ref *block.BlockRef, _ []*block.BlockRef) error {
			return res.checkStored(ctx, rec, state, ref, mark, counted, releasing, frees, delta)
		})
		if err != nil {
			return err
		}

		// Set the owed blocks apart, then count what each hole lacks, those
		// held roots reach first.
		trusted := counted != nil
		holes, err = res.holeCounts(ctx, rec, state, mark.AbsentRefs, false, trusted, tally, delta, namers)
		if err != nil {
			return err
		}
		lapsed, err := res.holeCounts(ctx, rec, state, mark.LapsedRefs, true, trusted, tally, delta, namers)
		holes = append(holes, lapsed...)
		return err
	})
	if err != nil {
		return res, err
	}

	// Count the unreached bytes stored without a list.
	if err := res.countUnlisted(ctx, store); err != nil {
		return res, err
	}

	// Record the holes under a live root.
	if !record || len(holes) == 0 {
		return res, nil
	}
	return res, recordHoles(ctx, store, holes, &res)
}

// countUnlisted counts the blocks whose bytes the store holds without a child
// list that the walk did not reach, checking each run's lists in one
// snapshot. A block a put lists after the run's snapshot counts too.
func (res *AuditResult) countUnlisted(ctx context.Context, store AdoptStore) error {
	return store.ScanBlocks(ctx, func(refs []*block.BlockRef) error {
		return store.View(ctx, func(rec *Records) error {
			for _, ref := range refs {
				if res.Mark.Has(ref) {
					continue
				}
				listed, err := rec.HasChildren(ctx, ref)
				if err != nil || listed {
					if err != nil {
						return err
					}
					continue
				}
				res.Unlisted++
				res.UnlistedSample = sample(res.UnlistedSample, ref)
			}
			return nil
		})
	})
}

// checkStored compares one stored block with the walk, the queue and the
// holders that reference it, taking the stored blocks in block key order. A
// block a paged release references is no leak: the release takes its parent's
// holder later.
func (res *AuditResult) checkStored(
	ctx context.Context,
	rec *Records,
	state *LivenessState,
	ref *block.BlockRef,
	mark *Mark,
	tally map[string]uint64,
	releasing *releaseCursor,
	frees bool,
	delta map[string]int64,
) error {
	// Skip an unmarked block, which the sweep deletes: it is absent from
	// the flip on, and its holders since then are checked once it leaves
	// the run. Then read its netted holders and whether the release in
	// progress references the block.
	res.Stored++
	key := BlockKey(ref)
	if unmarked, err := rec.Unmarked(ctx, key); err != nil || unmarked {
		return err
	}
	holders, ripe, err := rec.GetHolders(ctx, ref)
	if err != nil {
		return err
	}
	pending, err := releasing.has(ctx, key)
	if err != nil {
		return err
	}

	// Count a live block the collector would free, and a leak.
	queued := false
	if mark.Has(ref) && holders == 0 && frees && ripe <= state.GetUpCursor() {
		if queued, err = rec.tx.Exists(ctx, rec.queueKey(ripe, key)); err != nil {
			return err
		}
	}
	switch {
	case queued:
		res.LiveQueued++
		res.LiveQueuedSample = sample(res.LiveQueuedSample, ref)
	case !mark.Has(ref) && holders != 0 && !pending:
		res.Leaked++
	}

	// Count a block with fewer holders than reference it, when tally is
	// set.
	if tally == nil {
		return nil
	}
	if int64(holders)+delta[string(key)] < int64(tally[string(key)]) { //nolint:gosec // counts stay far below the int64 range.
		res.Undercount++
		res.UndercountSample = sample(res.UndercountSample, ref)
	}
	return nil
}

// tallyHolders counts, for each named block, the roots, the child lists and
// the paged release in progress that reference it, in rec. A stored block holds
// its children until its free, so every stored list counts, and a child a
// paged release has not reached yet still counts its parent. Leaving the
// release's children out would restore a hole's count one too low and free
// the hole while a root still reaches it. A list a park while Open released
// gave its children their downs and does not count: counting it would report
// each of its children undercounted and raise a hole's count by a holder
// nothing takes back.
func tallyHolders(ctx context.Context, rec *Records, state *LivenessState, absentSet map[string]struct{}) (map[string]uint64, map[string][][]byte, error) {
	// Count the roots that hold, leaving out the attested ones.
	tally := make(map[string]uint64)
	var namers map[string][][]byte
	if len(absentSet) != 0 {
		namers = make(map[string][][]byte, len(absentSet))
	}
	err := rec.ScanRoots(ctx, func(_, _ string, entry *RootEntry) error {
		if key := entry.GetHeld(); key != nil {
			tally[string(key)]++
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Count the child lists that hold, and record namers for absent blocks on
	// format 13 stores.
	released, err := rec.releasedLists(ctx)
	if err != nil {
		return nil, nil, err
	}
	err = rec.ScanChildren(ctx, func(ref *block.BlockRef, children []*block.BlockRef) error {
		parentKey := BlockKey(ref)
		if _, ok := released[string(parentKey)]; ok {
			return nil
		}
		for _, child := range children {
			ck := string(BlockKey(child))
			tally[ck]++
			if _, want := absentSet[ck]; want {
				namers[ck] = append(namers[ck], parentKey)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Count the children a paged release has not moved.
	err = rec.scanReleasePending(ctx, state.GetRelease(), func(child *block.BlockRef) error {
		tally[string(BlockKey(child))]++
		return nil
	})
	return tally, namers, err
}

// logTail sums what the logs not netted yet do to each block: +1 for each
// key of the up pages from the up cursor, and -1 for each key of the down
// pages left, which netting deletes as it nets them.
func logTail(ctx context.Context, rec *Records, state *LivenessState) (map[string]int64, error) {
	// Add +1 for each up key from the up cursor.
	delta := make(map[string]int64)
	add := func(keys []byte, d int64) error {
		return eachKey(keys, func(key []byte) error {
			delta[string(key)] += d
			return nil
		})
	}
	err := rec.scanUps(ctx, state.GetUpCursor(), func(_ uint64, keys []byte) (bool, error) {
		return true, add(keys, 1)
	})
	if err != nil {
		return nil, err
	}
	err = rec.scanDowns(ctx, state.GetDownCursor(), func(p downPage) (bool, error) {
		return true, add(p.keys, -1)
	})
	return delta, err
}

// holeCount is what an audit's snapshot gives the count of one hole.
type holeCount struct {
	// ref is the hole.
	ref *block.BlockRef
	// add is the holders the snapshot tallied beyond the hole's netted
	// holders and the logs not netted yet, none when those hold as many.
	add uint64
	// floor is the least netted holders the hole keeps, in a Volume the
	// collector does not net yet, whose counts change only by an adoption.
	floor uint64
	// lapsed reports that only roots whose lease lapsed reach the hole.
	lapsed bool
	// namers are the holding child-list keys in the audit snapshot that name
	// the hole, populated on format 13 stores for kindHoleNamer.
	namers [][]byte
}

// holeCounts returns, from the snapshot in rec, what each hole in absent that
// a holder references lacks in its count, using the tally and log delta of the
// same snapshot, and marks each lapsed when only lapsed roots reach it. It
// lists each hole in res.HoleRefs, and sets apart in res.OwedRefs each block
// the settle front owes a read, as owedRead describes, which it returns no
// count for. It lists a block that is not owed and that a format 13 store
// tracks as foreign, peer-held or pending under that kind instead, as
// listAbsent describes, and returns the same count for it, which recordHole
// skips while the record stands. trusted reports that the counts compare with the tally: the
// Volume is adopted and owes no recount.
//
// Invariant: in an adopted Volume, a hole's netted holders change after the
// snapshot only by netting a log page or a free's release, each by the
// change to its true holders, or by an underflow's floor at one, which
// leaves them higher. Land references a hole only through an up in the up log.
// So the holders the snapshot found missing are still missing when the hole is
// recorded, and adding them to its netted holders then counts every holder
// once, including one a Land gave the hole after the snapshot, which the
// counts or the logs not netted yet carry and the tally lacks.
func (res *AuditResult) holeCounts(
	ctx context.Context,
	rec *Records,
	state *LivenessState,
	absent []*block.BlockRef,
	lapsed, trusted bool,
	tally map[string]uint64,
	delta map[string]int64,
	namers map[string][][]byte,
) ([]holeCount, error) {
	adopted := state.GetAdoption() == Adoption_ADOPTION_ADOPTED
	holes := make([]holeCount, 0, len(absent))
	for _, ref := range absent {
		// Skip a block nothing references.
		key := BlockKey(ref)
		named := tally[string(key)]
		if named == 0 {
			continue
		}

		// Before the collector nets, keep the tally as the least holders.
		if !adopted {
			holes = append(holes, holeCount{ref: ref, floor: named, lapsed: lapsed, namers: namers[string(key)]})
			if err := res.listAbsent(ctx, rec, key, ref); err != nil {
				return nil, err
			}
			continue
		}

		// Otherwise find the holders the counts lack, and set an owed
		// block apart where the counts are trusted.
		holders, _, err := rec.GetHolders(ctx, ref)
		if err != nil {
			return nil, err
		}
		counted := int64(holders) + delta[string(key)] //nolint:gosec // counts stay far below the int64 range.
		if trusted {
			owed, err := owedRead(ctx, rec, key, counted, int64(named)) //nolint:gosec // counts stay far below the int64 range.
			if err != nil {
				return nil, err
			}
			if owed {
				res.Owed++
				res.OwedRefs = append(res.OwedRefs, ref)
				continue
			}
		}
		if err := res.listAbsent(ctx, rec, key, ref); err != nil {
			return nil, err
		}
		missing := int64(named) - counted //nolint:gosec // counts stay far below the int64 range.
		h := holeCount{ref: ref, lapsed: lapsed, namers: namers[string(key)]}
		if missing > 0 {
			h.add = uint64(missing)
		}
		holes = append(holes, h)
	}
	return holes, nil
}

// listAbsent lists the absent block ref at key, which holders reference and
// the settle front does not owe, in res: under the kind the records of a
// format 13 store track it as, foreign, peer-held or pending, and as a hole
// otherwise. A block with a hole record stays a hole, and a store before
// format 13 tracks none. recordHole skips the same kinds, so a block listed
// under one is a block no audit records as a hole while its record stands.
//
// Cost: up to four point reads for each such block.
func (res *AuditResult) listAbsent(ctx context.Context, rec *Records, key []byte, ref *block.BlockRef) error {
	// A recorded hole stays one, and a store before format 13 tracks none.
	tracked := []struct {
		kind byte
		refs *[]*block.BlockRef
	}{
		{kindHole, &res.HoleRefs},
		{kindForeign, &res.ForeignRefs},
		{kindPeer, &res.PeerRefs},
		{kindPending, &res.PendingRefs},
	}
	if !rec.HeldFormat() {
		tracked = nil
	}

	// List it under the first kind with a record, or as a hole.
	for _, t := range tracked {
		ok, err := rec.tx.Exists(ctx, rec.key(t.kind, key))
		if err != nil {
			return err
		}
		if ok {
			*t.refs = append(*t.refs, ref)
			return nil
		}
	}
	res.HoleRefs = append(res.HoleRefs, ref)
	return nil
}

// owedRead reports whether the absent block at key, which has no child list
// and which holders reference, is owed rather than a hole: it has no hole
// record, the settle front holds it, and counted, its netted holders with
// the logs not netted yet, exceeds named, the holders its namers give. A
// block never born keeps the implied holder its birth takes back in its
// count, so its count exceeds its namers, and its put takes that holder
// back and leaves each namer counted. A block born and then lost spent its
// implied holder at its birth, so its count is at most its namers, and only
// a hole record makes its put a refill that takes no holder back: without
// one, the put takes a namer's holder and the collector frees the block
// under it. So a block whose count does not exceed its namers stays a hole,
// on the front or not, and the caller asks only where the counts are
// trusted, on an adopted Volume that owes no recount.
//
// Invariant: a block is owed only when a put of it without a hole record,
// which takes one holder back, leaves its count at least its namers. That
// holds as well for a lost block whose count leaked a holder, which reads
// as owed and stays counted.
//
// Cost: up to two point reads, only for a block whose count exceeds its
// namers.
func owedRead(ctx context.Context, rec *Records, key []byte, counted, named int64) (bool, error) {
	// A count at most the namers may follow a birth, so the block stays a
	// hole.
	if counted <= named {
		return false, nil
	}

	// A recorded hole stays one, and the front holds an owed block.
	hole, err := rec.tx.Exists(ctx, rec.key(kindHole, key))
	if err != nil || hole {
		return false, err
	}
	return rec.tx.Exists(ctx, rec.key(kindFront, key))
}

// recordHoles records each hole in holes, sliceRecords per transaction,
// adding the holders its count lacks, as holeCounts describes: one netted
// holder stands for the parents a later put counts the hole as stored under,
// and the count holds the rest. It skips a block that a put stored, or an
// audit recorded, since the snapshot, and never lowers a count.
func recordHoles(ctx context.Context, store Store, holes []holeCount, res *AuditResult) error {
	_, err := eachSlice(ctx, store.Update, holes, nil, func(rec *Records, _ block.StoreOps, holes []holeCount) ([]holeCount, bool, error) {
		n := min(len(holes), sliceRecords)
		for _, h := range holes[:n] {
			if err := recordHole(ctx, rec, h, res); err != nil {
				return nil, false, err
			}
		}
		return holes[n:], n != len(holes), nil
	})
	return err
}

// recordHole records h as a hole and raises its netted holders by the
// holders its count lacks, or to its floor, unless a put stored it or an
// audit recorded it since the snapshot. It never lowers a count, so a hole
// whose counts hold more than the snapshot found keeps them.
func recordHole(ctx context.Context, rec *Records, h holeCount, res *AuditResult) error {
	// Skip a stored block and a recorded hole.
	listed, err := rec.HasChildren(ctx, h.ref)
	if err != nil || listed {
		return err
	}
	key := BlockKey(h.ref)
	hole, err := rec.tx.Exists(ctx, rec.key(kindHole, key))
	if err != nil || hole {
		return err
	}
	if rec.HeldFormat() {
		for _, kind := range []byte{kindPending, kindPeer, kindForeign} {
			if ok, err := rec.tx.Exists(ctx, rec.key(kind, key)); err != nil || ok {
				return err
			}
		}
	}

	// Record it, along with its snapshot namer entries on format 13 stores.
	if err := rec.addHole(ctx, key); err != nil {
		return err
	}
	for _, parentKey := range h.namers {
		if err := rec.putHoleNamer(ctx, key, parentKey); err != nil {
			return err
		}
	}
	res.Holes++
	if h.lapsed {
		res.LapsedHoles++
	}

	// Raise its netted holders.
	holders, ripe, err := rec.GetHolders(ctx, h.ref)
	if err != nil {
		return err
	}
	next := max(holders+h.add, h.floor)
	if next == holders {
		return nil
	}

	// A hole at zero holders leaves the queue. A refill writes its list back
	// without giving its children a holder, which is right: a stored block
	// holds its children until its free, and a root reaching a freed block
	// is the error LiveQueued reports.
	if holders == 0 {
		if err := rec.tx.Delete(ctx, rec.queueKey(ripe, key)); err != nil {
			return err
		}
	}
	return rec.SetHolders(ctx, h.ref, next, 0)
}

// AuditFront checks what kindFront documents while the generation is Open on
// an adopted Volume: each stored block with an unverified list that a young
// or verified list references is on the front, unless it has no holder, as the
// free proof pops it. The free proof and the flip rely on this invariant: the
// walk decodes only the front, so a block missing from it while a marked list
// references it and something holds it is never verified, and the sweep deletes
// it. It returns how many times a marked list references a block that breaks
// this invariant, and at most sampleSize of those blocks. Outside Open or
// before the adoption ends it checks nothing. It walks every child list and
// reads each child's records, so it suits a test or a copy host.
func AuditFront(ctx context.Context, rec *Records) (missing uint64, sample []*block.BlockRef, err error) {
	// Check only an adopted Volume while Open.
	state, err := rec.GetState(ctx)
	if err != nil || state.GetGeneration() != Generation_GENERATION_OPEN || state.GetAdoption() != Adoption_ADOPTION_ADOPTED {
		return 0, nil, err
	}

	// Check each child of each marked list.
	err = rec.scan(ctx, rec.key(kindChildren), nil, func(_ []byte, value func() ([]byte, error)) (bool, error) {
		// Decode a marked list.
		v, err := value()
		if err != nil || !listMarked(v) {
			return err == nil, err
		}
		children, err := DecodeChildren(v)
		if err != nil {
			return false, err
		}

		// Count each held unverified child off the front.
		for _, child := range children {
			key := BlockKey(child)
			listed, marked, err := rec.listState(ctx, key)
			if err != nil {
				return false, err
			}
			if !listed || marked {
				continue
			}
			front, err := rec.tx.Exists(ctx, rec.key(kindFront, key))
			if err != nil {
				return false, err
			}
			if front {
				continue
			}
			holders, _, err := rec.GetHolders(ctx, child)
			if err != nil {
				return false, err
			}
			if holders == 0 {
				continue
			}
			missing++
			if len(sample) < sampleSize {
				sample = append(sample, child)
			}
		}
		return true, nil
	})
	return missing, sample, err
}
