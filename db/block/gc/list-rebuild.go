package block_gc

import (
	"bytes"
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/net/hash"
)

// listRebuildBatch bounds the child lists one rebuild transaction writes.
const listRebuildBatch = 4096

// ErrListRebuildAdopting is returned by a list rebuild on a Volume an
// adoption is counting: the count may already have read the list.
var ErrListRebuildAdopting = errors.New("the volume is adopting; rebuild child lists before or after an adoption")

// ErrListsVerified is returned by a list rebuild on a Volume whose old
// generation is no longer Open: the settle flipped it, so every list a holder
// reaches is marked, and a rewrite would change a list the sweep reads.
var ErrListsVerified = errors.New("the volume's old generation has settled; there is nothing to rebuild")

// rebuildable returns the error a list rebuild gets on a Volume in state, or
// nil when it may rewrite lists.
func rebuildable(state *LivenessState) error {
	switch {
	case state.GetAdoption() == Adoption_ADOPTION_ADOPTING:
		return ErrListRebuildAdopting
	case state.GetGeneration() != Generation_GENERATION_OPEN:
		return ErrListsVerified
	}
	return nil
}

// ListRebuild is the typed walk of the settle of a Volume's old generation, as
// settle.go describes: a walker that decodes each block by its type, which only
// a walk from the roots can know, hands it each block's refs through Verify,
// and the rebuild writes the block's list from them, marked, in bounded
// transactions that yield to writers. Writing a marked list takes the block off
// the run and the front and pushes its unverified children onto the front, so
// the front holds what the walk still owes and the settle flips only once the
// front is empty.
//
// A marked list is compared too, since Land and the rebuild mark a list with
// whatever refs their caller hands them, and the walker can verify one block
// twice in a run, under two types: the first, short, marks the list, and the
// second must still add the children it lacks. A marked list that lacks a
// decoded child is rewritten as the union, still marked, and notes the rewrite.
// One that references every child is not written.
//
// Invariant: a short or uncertain list can only delay deletion.
// After a walk finishes with an empty front, every list a root reaches through
// the walker references every child the run decoded from its block's content.
// An undecodable read changes no list, as apply states. Marks and the run's
// completion proof from an earlier ListVerifierRevision are unverified.
//
// Verify writes the union of the stored list and the refs, since a list may
// lack a child and referencing one more only keeps a block longer. Refs that
// lack a child an unverified stored list references are refused, not written: a
// stored list can only miss children, so such refs come from a wrong decoder,
// and the block stays on the front, which holds the flip. VerifyNamedAs also
// takes the hashes the block's bytes name, and such a child is not refused:
// the bytes still reference it, so the list keeps it, as dropsChild states,
// and the list gains every named block, held or not. A marked list is past
// the front, so a refusal would leave it lacking with nothing to hold the flip,
// and the sweep would free the child it lacks: it takes the union whatever else
// it references, and MarkedRefused reports the disagreement. A child only a
// wrong decoder references has no marked list, so it joins the front and holds
// the flip. On an adopted Volume a list that gains a child logs the child's
// up in the batch's transaction, as logUps describes, except for a released
// park's list, which holds nothing until its unpark revives every child it
// names. A batch that gains a parked child, and every rewriting batch under
// RecountOnRewrite, records instead that the counts owe a recount, which the
// flip reads to return the Volume to unadopted first.
//
// The walker reads through the Volume's full read chain, peers included,
// and fills nothing, so a block the Volume lacks, as a peer's cache lacks
// what it never read, is decoded and verified like a stored one: its list
// is written without its bytes, as an evicted block keeps its list, and
// holds the stored blocks below it, which no count held while it had none.
// A block no read resolves is not verified, and stays on the front while
// it has holders, so it holds the flip.
//
// It runs on an unadopted or an adopted Volume, but not while an adoption
// counts, and only while the old generation is Open. OpenListCheck starts a
// dry run, which writes nothing.
type ListRebuild struct {
	// store is the Volume.
	store Store
	// dryRun compares the lists and counts what a rebuild would write.
	dryRun bool
	// frontPushes counts committed transactions that pushed the front
	// without moving the generation. Failed attempts never count.
	frontPushes uint64
	// pending are the blocks not yet written.
	pending []pendingList
	// res counts the results.
	res ListRebuildResult
	// budget is how long each write transaction's own work holds the
	// writer, as UpkeepSlices describes, or zero for one transaction per
	// batch.
	budget time.Duration
}

// FrontPushes counts front epoch advances attributable to this rebuild
// alone. A walk can discount these when scheduling its next graph pass.
// A generation change always needs a fresh pass.
func (r *ListRebuild) FrontPushes() uint64 {
	return r.frontPushes
}

// pendingList is one block Verify or Undecodable queued.
type pendingList struct {
	// entry holds the block's ref and decoded walk refs.
	entry *block.PutBatchEntry
	// held holds the decoded held-only refs (such as cross-bucket ObjectRef
	// roots) recorded in kindHeld on format 13 stores.
	held []*block.BlockRef
	// named holds the hashes the block's bytes name, which vouch for a
	// stored child the decoded refs lack, as dropsChild describes.
	named []*block.BlockRef
	// typ records the block's decoded type, for the samples.
	typ string
	// undecodable reports that the walker could not decode the block, so it
	// is only counted when its list is marked.
	undecodable bool
}

// OpenListRebuild starts a list rebuild of store, refusing a Volume an
// adoption is counting with ErrListRebuildAdopting and one whose old
// generation is not Open with ErrListsVerified.
func OpenListRebuild(ctx context.Context, store Store) (*ListRebuild, error) {
	err := store.View(ctx, func(rec *Records) error {
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		return rebuildable(state)
	})
	if err != nil {
		return nil, err
	}
	return &ListRebuild{store: store, budget: upkeepBudget(store)}, nil
}

// OpenListCheck starts a dry run of a list rebuild of store, in any state:
// it compares each list with its block's refs in read transactions and
// counts what a rebuild would write, writing nothing.
func OpenListCheck(store Store) *ListRebuild {
	return &ListRebuild{store: store, dryRun: true}
}

// Verify records that ref's decoded refs are refs, writing its list with
// the next batch.
func (r *ListRebuild) Verify(ctx context.Context, ref *block.BlockRef, refs []*block.BlockRef) error {
	return r.VerifyAs(ctx, ref, refs, "")
}

// VerifyAs is Verify for a block decoded as the type typ records, which the
// samples carry.
func (r *ListRebuild) VerifyAs(ctx context.Context, ref *block.BlockRef, refs []*block.BlockRef, typ string) error {
	return r.VerifyNamedAs(ctx, ref, refs, nil, typ)
}

// VerifyNamedAs is VerifyAs with named, the hashes a scan of the block's
// bytes found outside refs, such as refwalk.VerifyBlockRefs returns. Each
// named hash is a child, whether or not the Volume holds its block: the
// rebuild adds it to refs in the transaction that writes the list, so the
// block gains the list as its holder, and one the Volume does not hold joins
// the front as owed, as an absent decoded child does (Records.pushOwed),
// since it may hold stored descendants. named also keeps an unverified list
// from being refused for a stored child the bytes name and the decoded refs
// lack, as dropsChild states.
func (r *ListRebuild) VerifyNamedAs(ctx context.Context, ref *block.BlockRef, refs, named []*block.BlockRef, typ string) error {
	return r.VerifyEdgesAs(ctx, ref, refs, nil, named, typ)
}

// VerifyEdgesAs is VerifyNamedAs with held, the block's decoded held-only
// references (such as cross-bucket ObjectRef roots). On format 13 stores,
// edges in held \ (refs ∪ named) are recorded in kindHeld with listMarkHeld
// and kept in the kindChildren union, demoting pre-format-13 walk edges to
// held-only (DemoteHeld) so unrefScan can convert absent held-only children
// to kindForeign. On format 12 stores, held joins the union list like refs.
func (r *ListRebuild) VerifyEdgesAs(ctx context.Context, ref *block.BlockRef, refs, held, named []*block.BlockRef, typ string) error {
	return r.queue(ctx, pendingList{entry: &block.PutBatchEntry{Ref: ref, Refs: refs}, held: held, named: named, typ: typ})
}

// Undecodable records that the walker reached ref, as the type typ records, and
// could not decode it, or not with certainty. The rebuild counts and samples a
// marked list, and writes no list, as apply states.
func (r *ListRebuild) Undecodable(ctx context.Context, ref *block.BlockRef, typ string) error {
	return r.queue(ctx, pendingList{entry: &block.PutBatchEntry{Ref: ref}, typ: typ, undecodable: true})
}

// queue adds p to the next batch, flushing a full one.
func (r *ListRebuild) queue(ctx context.Context, p pendingList) error {
	r.pending = append(r.pending, p)
	if len(r.pending) < listRebuildBatch {
		return nil
	}
	return r.flush(ctx)
}

// Flush writes the pending lists, or on a dry run compares them, and returns
// the tally of every block handed to the rebuild so far. A caller that records
// its progress, such as the blocks its walk finished, flushes first, so the
// progress it records covers only lists already written or compared.
func (r *ListRebuild) Flush(ctx context.Context) (ListRebuildResult, error) {
	err := r.flush(ctx)
	return r.res, err
}

// listVerdict is what verifyOne did with one block's decoded refs.
type listVerdict int

const (
	// listVerified is a block whose stored list referenced every child its
	// refs reference.
	listVerified listVerdict = iota
	// listRewritten is a block whose list was missing or lacked a child.
	listRewritten
	// listDropped is a block whose refs lack a child its stored list
	// references.
	listDropped
)

// flush writes the pending lists while no adoption counts and the
// generation is Open, in transactions each bounded by the budget, or on a
// dry run compares them in one read snapshot, letting a waiting writer in
// after each. The rebuild is upkeep a later run redoes, so its transactions
// take background admission whatever context the walker passes, and a
// foreground writer waits behind at most one transaction: the budget and one
// list past it, or one batch without a budget. Each transaction rechecks that
// the Volume is rebuildable, and each committed one takes its lists off the
// pending batch and adds their tally, so a flush an error stops keeps exactly
// the lists not yet written pending, and a retry counts none twice.
func (r *ListRebuild) flush(ctx context.Context) error {
	// Compare each marked list on a dry run.
	if r.dryRun && len(r.pending) != 0 {
		var res ListRebuildResult
		var n int
		err := r.store.View(ctx, func(rec *Records) error {
			var err error
			res = r.res.samples()
			_, _, n, err = r.apply(ctx, rec, nil, &res, false, sliceClock{})
			return err
		})
		return r.added(ctx, res, n, err)
	}

	// Write each list from its refs, a slice at a time.
	for len(r.pending) != 0 {
		var res ListRebuildResult
		var n int
		var pushed bool
		err := updateUpkeep(block.WithBackground(ctx), r.store, func(rec *Records, blocks block.StoreOps) error {
			// Refuse a Volume an adoption is counting or the settle flipped.
			clk := startClock(r.budget)
			res, n = r.res.samples(), 0
			state, err := rec.GetState(ctx)
			if err != nil {
				return err
			}
			if err := rebuildable(state); err != nil {
				return err
			}

			// Verify the slice's blocks, then log the gained children's
			// ups, or record a recount the counts owe.
			rewrote, ups, handled, err := r.apply(ctx, rec, blocks, &res, true, clk)
			if err != nil {
				return err
			}
			n = handled
			pushed = rec.PushedFront() && !rec.GenerationMoved()
			if !rewrote {
				return nil
			}
			return logRebuilt(ctx, rec, state, ups)
		})
		if err == nil && pushed {
			r.frontPushes++
		}
		if err := r.added(ctx, res, n, err); err != nil {
			return err
		}
	}
	return nil
}

// added adds the tally res of a committed slice that handled the first n
// pending lists, takes them off the batch, and lets a waiting writer in. A
// slice that failed with err changes nothing.
func (r *ListRebuild) added(ctx context.Context, res ListRebuildResult, n int, err error) error {
	if err != nil {
		return err
	}
	r.res.add(res)
	r.pending = slices.Delete(r.pending, 0, n)
	return context.Cause(ctx)
}

// logRebuilt gives the children a rebuild batch's lists gained, ups, the
// holders the lists now give them: on an adopted Volume it logs their ups,
// unless one is parked or RecountOnRewrite is set, when it records that the
// counts owe a recount instead. An unadopted Volume counts nothing.
func logRebuilt(ctx context.Context, rec *Records, state *LivenessState, ups [][]byte) error {
	if state.GetAdoption() != Adoption_ADOPTION_ADOPTED || len(ups) == 0 {
		return nil
	}
	if !rec.recount {
		logged, err := rec.logUps(ctx, state, ups, true)
		if err != nil {
			return err
		}
		if logged {
			return rec.SetState(ctx, state)
		}
	}
	return rec.noteRewrite(ctx, state)
}

// apply verifies the pending blocks in rec in order until clk is spent,
// counting into res, writing the lists when write is set and otherwise
// counting what it would write, and reports whether a list gained a child,
// when writing the children the written lists gained, which lack the holder
// each list now gives them, and how many blocks it handled, at least one. A
// block's refs gain each named hash, as VerifyNamedAs describes.
//
// Invariant: an undecodable read changes no list. An uncertain read carries no
// evidence about a block's refs, so a marked list, which its writer or a
// decoding walk wrote from the block's content, keeps its mark and children,
// and an unmarked list stays where it is, on the front and run while held,
// with every child it records.
func (r *ListRebuild) apply(ctx context.Context, rec *Records, blocks block.StoreOps, res *ListRebuildResult, write bool, clk sliceClock) (bool, [][]byte, int, error) {
	var rewrote bool
	var ups [][]byte
	for i, p := range r.pending {
		// End the slice once the clock is spent.
		if i != 0 && clk.spent() {
			return rewrote, ups, i, nil
		}

		// Preserve walk refs (plus named hashes) separate from held-only refs
		// for format 13 kindHeld, while comparing the full union against any
		// existing marked list.
		walkRefs := p.entry.Refs
		if len(p.named) != 0 {
			walkRefs = append(slices.Clip(walkRefs), p.named...)
		}
		allRefs := walkRefs
		if len(p.held) != 0 {
			allRefs = append(slices.Clip(allRefs), p.held...)
		}
		allPending := p
		if len(p.named) != 0 || len(p.held) != 0 {
			allPending.entry = &block.PutBatchEntry{Ref: p.entry.Ref, Refs: allRefs}
		}

		// Read the list, and compare a marked one with the full decoded refs.
		key := BlockKey(p.entry.Ref)
		value, listed, err := rec.tx.Get(ctx, rec.key(kindChildren, key))
		if err != nil {
			return false, nil, 0, err
		}
		marked := listed && listMarked(value)
		var lacking bool
		if marked {
			if lacking, err = res.compareMarked(allPending, value); err != nil {
				return false, nil, 0, err
			}
		}

		// Leave the list of an uncertain read, which compareMarked counted.
		if p.undecodable {
			continue
		}

		// A current marked list already references every decoded child, unless
		// format 13 needs to update kindHeld (demoting held-only edges or
		// promoting walk edges out of kindHeld).
		if marked && !lacking {
			if !rec.HeldFormat() || (len(p.held) == 0 && !listHasHeldMark(value)) {
				continue
			}
			needsHeld, err := needsHeldUpdate(ctx, rec, key, value, walkRefs, p.held)
			if err != nil {
				return false, nil, 0, err
			}
			if !needsHeld {
				continue
			}
		}

		// Write the list, or on a dry run judge it.
		var verdict listVerdict
		if write {
			verdict, ups, err = verifyOne(ctx, rec, blocks, p, walkRefs, value, listed, ups)
		} else {
			verdict, err = judgeList(value, listed, allPending)
		}
		if err != nil {
			return false, nil, 0, err
		}
		switch verdict {
		case listRewritten:
			res.Rewritten++
			rewrote = true
			fallthrough
		case listVerified:
			res.Verified++
		case listDropped:
			res.Dropped++
			res.DroppedSample = sample(res.DroppedSample, p.entry.Ref)
		}
	}
	return rewrote, ups, len(r.pending), nil
}

// needsHeldUpdate reports whether a current marked list at key needs its format
// 13 kindHeld sidecar updated: either adding held-only edges from held \
// walkRefs or promoting edges now in walkRefs out of kindHeld.
func needsHeldUpdate(ctx context.Context, rec *Records, key, value []byte, walkRefs, held []*block.BlockRef) (bool, error) {
	// Compute heldOnly = held \ walkRefs.
	walkPacked := EncodeChildren(walkRefs)
	heldOnly, err := subtractChildren(EncodeChildren(held), walkPacked)
	if err != nil {
		return false, err
	}
	if !listHasHeldMark(value) {
		return len(heldOnly) != 0, nil
	}

	// Read the current kindHeld sidecar and check for demotions or promotions.
	oldHeld, found, err := rec.tx.Get(ctx, rec.key(kindHeld, key))
	if err != nil {
		return false, err
	}
	if len(heldOnly) != 0 && (!found || !containsChildren(oldHeld, heldOnly)) {
		return true, nil
	}
	if !found || len(oldHeld) == 0 || len(walkPacked) == 0 {
		return false, nil
	}
	remaining, err := subtractChildren(oldHeld, walkPacked)
	if err != nil {
		return false, err
	}
	return !bytes.Equal(remaining, oldHeld), nil
}

// judgeList returns what verifyOne would do with a list value, listed or
// not, given the pending block p, writing nothing.
func judgeList(value []byte, listed bool, p pendingList) (listVerdict, error) {
	// A missing list is written from the refs.
	if !listed {
		return listRewritten, nil
	}

	// An unverified one is refused when it references a child neither the
	// refs nor the bytes name.
	old, encoded := listKeys(value), EncodeChildren(p.entry.Refs)
	if !listMarked(value) {
		if drops, err := dropsChild(old, encoded, p.named); err != nil || drops {
			return listDropped, err
		}
	}

	// A listed one is otherwise kept, or rewritten as the union.
	union, err := unionChildren(old, encoded)
	if err != nil || bytes.Equal(union, old) {
		return listVerified, err
	}
	return listRewritten, nil
}

// verifyOne writes the list of the pending block p from its decoded refs,
// marked, while the generation is Open, given its list value and whether it
// is listed: a missing list from the refs, a listed one, unverified or a
// marked one that lacks a child, as the union, as mergeList describes. An
// unverified list that dropsChild refuses is not written. A marked list is
// past the front, so it takes the union whatever else it references. A missing
// list is written whether or not the Volume stores the bytes, and ends the
// block's hole record, since the list now holds its children. The audit walk
// counts such a block as ListedAbsent, the refill's input. A refused list is
// left as it was, unverified and on the front. On format 13 stores, verifyOne
// also maintains kindHeld with listMarkHeld for held-only edges (DemoteHeld),
// writes kindHoleNamer for any hole/pending child in the marked list
// (HoleNamersComplete), and pushes only stored held-only children via
// pushHeldOwed so absent held-only children stay eligible for kindForeign. It
// appends to ups the children the written list gained, every child of a
// missing one, unless the block is a released park, whose list holds nothing
// until its unpark revives it.
func verifyOne(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	p pendingList,
	walkRefs []*block.BlockRef,
	value []byte,
	listed bool,
	ups [][]byte,
) (listVerdict, [][]byte, error) {
	// Encode walk, held, and combined decoded refs.
	key := BlockKey(p.entry.Ref)
	walkEncoded := EncodeChildren(walkRefs)
	heldEncoded := EncodeChildren(p.held)
	decodedAll, err := unionChildren(walkEncoded, heldEncoded)
	if err != nil {
		return listVerified, ups, err
	}

	// Compute the full union and verify an unverified stored list does not
	// drop any child outside decodedAll and named.
	var packed []byte
	verdict := listRewritten
	if !listed {
		packed = decodedAll
		if err := rec.tx.Delete(ctx, rec.key(kindHole, key)); err != nil {
			return listVerified, ups, err
		}
		if err := rec.revokeUnowedAtBirth(ctx, key); err != nil {
			return listVerified, ups, err
		}
	} else {
		old := listKeys(value)
		if !listMarked(value) {
			drops, err := dropsChild(old, decodedAll, p.named)
			if err != nil || drops {
				return listDropped, ups, err
			}
		}
		packed, err = unionChildren(old, decodedAll)
		if err != nil {
			return listVerified, ups, err
		}
		if bytes.Equal(packed, old) {
			verdict = listVerified
		}
	}

	// On format 13, compute the held-only sidecar (oldHeld ∪ heldEncoded) \
	// walkEncoded and write listMarkHeld + kindHeld when non-empty.
	var oldHeld, newHeld []byte
	if rec.HeldFormat() {
		if listed && listHasHeldMark(value) {
			val, found, err := rec.tx.Get(ctx, rec.key(kindHeld, key))
			if err != nil {
				return listVerified, ups, err
			}
			if found && len(val) != 0 {
				oldHeld = val
			}
		}
		combinedHeld, err := unionChildren(oldHeld, heldEncoded)
		if err != nil {
			return listVerified, ups, err
		}
		if len(combinedHeld) != 0 {
			newHeld, err = subtractChildren(combinedHeld, walkEncoded)
			if err != nil {
				return listVerified, ups, err
			}
		}
	}

	// Write the marked child list and format 13 kindHeld sidecar.
	if rec.HeldFormat() && len(newHeld) != 0 {
		if err := rec.tx.Set(ctx, rec.key(kindHeld, key), newHeld); err != nil {
			return listVerified, ups, err
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, key), append(bytes.Clone(listMarkHeld), packed...)); err != nil {
			return listVerified, ups, err
		}
		if !containsChildren(oldHeld, newHeld) {
			rec.demotedHeld = true
		}
	} else {
		if rec.HeldFormat() {
			if err := rec.tx.Delete(ctx, rec.key(kindHeld, key)); err != nil {
				return listVerified, ups, err
			}
		}
		if err := rec.tx.Set(ctx, rec.key(kindChildren, key), markList(packed)); err != nil {
			return listVerified, ups, err
		}
	}

	// Record format 13 hole namers for any child that is already a hole or
	// pending so single-transaction write-off sees this marked list.
	if rec.HeldFormat() && len(packed) != 0 {
		if err := rec.putHoleNamersForOld(ctx, key, packed); err != nil {
			return listVerified, ups, err
		}
	}

	// Check whether key is a released park (whose list holds nothing until
	// unpark revives it), then gather gained children for holding lists.
	var released bool
	if verdict == listRewritten || (rec.HeldFormat() && len(newHeld) != 0) {
		var err error
		released, err = rec.releasedPark(ctx, key)
		if err != nil {
			return listVerified, ups, err
		}
	}
	if verdict == listRewritten && !released {
		ups, err = appendGained(ups, listKeys(value), packed)
		if err != nil {
			return listVerified, ups, err
		}
	}

	// Keep the front and Foreign invariants: walk children go through
	// markedYoung, and format 13 held-only children of holding lists go
	// through pushHeldOwed.
	walkPacked := packed
	if rec.HeldFormat() && len(newHeld) != 0 {
		walkPacked, err = subtractChildren(packed, newHeld)
		if err != nil {
			return listVerified, ups, err
		}
	}
	if err := rec.markedYoung(ctx, key, walkPacked, nil); err != nil {
		return verdict, ups, err
	}
	if rec.HeldFormat() && len(newHeld) != 0 && !released {
		if err := rec.pushHeldOwed(ctx, blocks, newHeld); err != nil {
			return verdict, ups, err
		}
	}
	return verdict, ups, nil
}

// Finish writes the pending lists and reports the blocks the front still
// holds: the unverified blocks a holder reaches that no Verify wrote, such
// as a block the walker could not decode or one whose refs were refused. A
// dry run wrote nothing, so it reports the front as it stood before any
// rebuild, not what one would leave. It counts them in slices that each read
// sliceRecords front entries, so it yields to writers on a live Volume. The
// settle flips once the front is empty and the run is complete.
func (r *ListRebuild) Finish(ctx context.Context) (ListRebuildResult, error) {
	// Write what is pending.
	if err := r.flush(ctx); err != nil {
		return r.res, err
	}

	// Count the front and keep a sample of it.
	r.res.Front, r.res.FrontSample = 0, nil
	err := r.EachFront(ctx, func(ref *block.BlockRef) error {
		r.res.Front++
		if len(r.res.FrontSample) < sampleSize {
			r.res.FrontSample = append(r.res.FrontSample, ref)
		}
		return nil
	})
	return r.res, err
}

// MarkedBatch reports which blocks in refs already carry the current verifier
// mark on their stored kindChildren record, read in one batched snapshot.
func (r *ListRebuild) MarkedBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Return early on an empty request.
	out := make([]bool, len(refs))
	if len(refs) == 0 {
		return out, nil
	}

	// Read all kindChildren records in one batched snapshot.
	var err error
	err = r.store.View(ctx, func(rec *Records) error {
		out, err = MarkedBatchInRecords(ctx, rec, refs)
		return err
	})
	return out, err
}

// MarkedBatchInRecords reports which blocks in refs already carry the current
// verifier mark on their stored kindChildren record inside an open Records
// snapshot, allowing a caller with an active read snapshot to share its
// background block cache without opening a fresh View transaction per batch.
func MarkedBatchInRecords(ctx context.Context, rec *Records, refs []*block.BlockRef) ([]bool, error) {
	// Return early on an empty request.
	out := make([]bool, len(refs))
	if len(refs) == 0 {
		return out, nil
	}

	// Build the liveness child-list keys (O(len(refs)), bounded by walk batchSize)
	// and fetch them in one sorted batch.
	keys := make([][]byte, len(refs))
	for i, ref := range refs {
		keys[i] = rec.key(kindChildren, BlockKey(ref))
	}
	vals, found, err := kvtx.GetBatch(ctx, rec.tx, keys)
	if err != nil {
		return nil, err
	}

	// Record which entries carry the current verifier mark.
	for i := range refs {
		if found[i] && listMarked(vals[i]) {
			out[i] = true
		}
	}
	return out, nil
}

// HasFront reports whether the settle front currently holds at least one entry.
func (r *ListRebuild) HasFront(ctx context.Context) (bool, error) {
	var has bool
	err := r.store.View(ctx, func(rec *Records) error {
		var err error
		has, err = rec.anyKey(ctx, rec.key(kindFront))
		return err
	})
	return has, err
}

// EachFront calls visit with each block on the front, in key order. It reads
// the front in slices of sliceRecords entries and visits each slice once its
// view ends, so it yields to writers on a live Volume and holds one slice.
func (r *ListRebuild) EachFront(ctx context.Context, visit func(ref *block.BlockRef) error) error {
	_, err := r.eachFront(ctx, nil, func(ref *block.BlockRef) (bool, error) {
		return true, visit(ref)
	})
	return err
}

// eachFront calls visit with each block on the front from the block key from
// on, in key order, as EachFront does, until visit returns false, which
// declines that block. It returns the declined block's key, to resume at, or
// nil once it visited the front's last block.
func (r *ListRebuild) eachFront(ctx context.Context, from []byte, visit func(ref *block.BlockRef) (bool, error)) ([]byte, error) {
	for {
		// Read one slice of front keys.
		var next []byte
		var keys [][]byte
		err := r.store.View(ctx, func(rec *Records) error {
			next, keys = nil, keys[:0]
			return rec.scan(ctx, rec.key(kindFront), from, func(key []byte, _ func() ([]byte, error)) (bool, error) {
				if len(keys) == sliceRecords {
					next = bytes.Clone(key)
					return false, nil
				}
				keys = append(keys, bytes.Clone(key))
				return true, nil
			})
		})
		if err != nil {
			return nil, err
		}

		// Visit the slice outside its view.
		for _, key := range keys {
			ref, _, err := ParseBlockKey(key)
			if err != nil {
				return nil, err
			}
			more, err := visit(ref)
			if err != nil || !more {
				return key, err
			}
		}
		if next == nil {
			return nil, nil
		}
		from = next
	}
}

// unionChildren returns the encoded child list naming every child of the
// encoded lists a and b, which hold distinct block keys in bytes.Compare
// order, as EncodeChildren writes them.
func unionChildren(a, b []byte) ([]byte, error) {
	out := make([]byte, 0, max(len(a), len(b)))
	for len(a) != 0 || len(b) != 0 {
		x, okA := nextBlockKey(a)
		y, okB := nextBlockKey(b)
		switch {
		case len(a) != 0 && !okA, len(b) != 0 && !okB:
			return nil, errBadBlockKey
		case !okB || okA && bytes.Compare(x, y) < 0:
			out, a = append(out, x...), a[len(x):]
		case !okA || bytes.Compare(x, y) > 0:
			out, b = append(out, y...), b[len(y):]
		default:
			out, a, b = append(out, x...), a[len(x):], b[len(y):]
		}
	}
	return out, nil
}

// appendGained appends to keys each block key of the encoded child list
// union that the encoded list old, which union contains, lacks. Both hold
// distinct block keys in bytes.Compare order, as EncodeChildren writes them.
func appendGained(keys [][]byte, old, union []byte) ([][]byte, error) {
	for len(union) != 0 {
		u, ok := nextBlockKey(union)
		if !ok {
			return nil, errBadBlockKey
		}
		union = union[len(u):]
		if len(old) != 0 {
			o, ok := nextBlockKey(old)
			if !ok {
				return nil, errBadBlockKey
			}
			if bytes.Equal(o, u) {
				old = old[len(o):]
				continue
			}
		}
		keys = append(keys, u)
	}
	if len(old) != 0 {
		return nil, errBadBlockKey
	}
	return keys, nil
}

// dropsChild reports whether the unverified stored list old references a
// child that neither encoded, the block's decoded refs as EncodeChildren
// packs them, nor named, the hashes its bytes name, holds. A stored list
// can only miss children, so a child the decoded refs lack comes from a
// wrong decoder, or from a decoder that does not report every ref the
// bytes hold, such as a type that leaves one out of its refs. A child the
// bytes name is the second case, so the list keeps it.
//
// Invariant: named never removes a child. The written list is old's union
// with encoded, which apply fills with every named hash. A named hash that
// is no ref, such as a stranger a scan of plain bytes finds, is written only
// as a holder, so it can only keep a block, and one no block answers stays
// on the front as owed, which holds the flip. A child in neither set is
// refused as before, and the block stays on the front.
func dropsChild(old, encoded []byte, named []*block.BlockRef) (bool, error) {
	// Most lists hold only decoded refs, which need no named set.
	if containsChildren(encoded, old) {
		return false, nil
	}
	if len(named) == 0 {
		return true, nil
	}

	// Vouch for each stored child the bytes name.
	vouched, err := unionChildren(encoded, EncodeChildren(named))
	if err != nil {
		return false, err
	}
	return !containsChildren(vouched, old), nil
}

// containsChildren reports whether the encoded child list has holds every
// child of the encoded list want. Both hold distinct block keys in
// bytes.Compare order, as EncodeChildren writes them.
func containsChildren(has, want []byte) bool {
	for len(want) != 0 {
		w, ok := nextBlockKey(want)
		if !ok {
			return false
		}
		for {
			h, ok := nextBlockKey(has)
			if !ok {
				return false
			}
			has = has[len(h):]
			if c := bytes.Compare(h, w); c == 0 {
				break
			} else if c > 0 {
				return false
			}
		}
		want = want[len(w):]
	}
	return true
}

// nextBlockKey returns the block key at the start of b, as ParseBlockKey
// reads it, without decoding it.
func nextBlockKey(b []byte) ([]byte, bool) {
	if len(b) == 0 {
		return nil, false
	}
	size := hash.HashType(b[0]).GetHashLen()
	if size <= 0 || len(b)-1 < size {
		return nil, false
	}
	return b[:1+size], true
}
