package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// AdoptStore is the Volume an audit runs in.
type AdoptStore interface {
	Store
	// BlockStored reports whether the Volume holds the bytes of ref.
	BlockStored(ctx context.Context, ref *block.BlockRef) (bool, error)
	// ScanBlocks calls fn with runs of the blocks whose bytes the Volume
	// holds, in key order, each run read in a snapshot of its own.
	ScanBlocks(ctx context.Context, fn func(refs []*block.BlockRef) error) error
}

// AdoptResult is what an adoption counted.
type AdoptResult struct {
	// Already reports that the Volume was adopted, so nothing was counted.
	Already bool
	// Blocks counts the blocks stored when the adoption began.
	Blocks uint64
	// Roots counts the named roots when the adoption began.
	Roots uint64
	// Counted counts the stored blocks given a count record: those with more
	// than one holder.
	Counted uint64
	// Queued counts the stored blocks no holder references, queued at zero,
	// so the collector frees them once the Volume is adopted.
	Queued uint64
	// Unknown counts the holders referencing a block whose bytes the Volume
	// stores without a child list. Any refuses the adoption, unless Ignored
	// accounts for every one.
	Unknown uint64
	// Ignored counts the holders among Unknown that the adoption ignored,
	// each a listed block its counts prove unheld, as AdoptStrictness
	// describes.
	Ignored uint64
	// UnknownSample lists up to sampleSize of the blocks, from the slices
	// this run counted: a resumed run does not sample the ones before.
	UnknownSample []*block.BlockRef
}

// ErrAdoptUnknown is returned by Adopt when a root or a stored block references
// a block whose bytes the Volume stores without a child list: the children that
// block references would hold nothing, so its counts cannot be known. Write the
// missing child lists, then adopt again.
var ErrAdoptUnknown = errors.New("named blocks are stored without a child list")

// AdoptStrictness is implemented by a Store that chooses how its adoptions
// treat the holders of a block stored without a child list. By default an
// adoption refuses such a holder unless its own counts prove the holder, a
// listed block, unheld: no root in any bucket, leased or not, and no listed
// parent, or only parents proven unheld the same way. Such a holder is
// garbage the collector frees, and the block it held stays at one holder more
// than its namers, so the collector never frees that block. A Store that
// reports AdoptStrictListless refuses every such holder, as adoption did
// before the rule.
type AdoptStrictness interface {
	// AdoptStrictListless reports whether the adoption refuses every holder
	// of a block stored without a child list.
	AdoptStrictListless() bool
}

// ErrAdoptSuperseded is returned by Adopt when another adoption, in this
// process or another on the same store, or a Volume opening, took the Volume
// from it. It writes nothing more and leaves the other run's records alone.
var ErrAdoptSuperseded = errors.New("another adoption superseded this one")

// Adopt counts the holders of every block of a Volume whose counts nobody
// trusts, from its child lists and named roots alone, and marks it adopted,
// after which the collector nets the logs and may free. It follows the
// protocol Adopt.tla checks.
//
// A claim takes the unadopted Volume under the run's name and clears every
// record the counts derive from, the logs included, while Land keeps no logs
// on an unadopted Volume. The mark then marks it adopting with the up cursor
// at the up log's end and the time stamped, so every Land after it logs its
// holders and the count needs only the Volume as it was at the mark: the
// holders of a block are the roots and the stored blocks whose child lists
// reference it. Adopt streams: it scans the roots and the child lists in key
// order, sliceRecords per transaction, yielding to waiting writers between
// them, and keeps only its scan position and one slice in memory, writing each
// holder into the block's count record as it finds it. While it runs, Land
// marks each block it gives birth to ('B') and records the first block each
// root it moves held at the mark ('A'), so a later slice skips a child list
// born after the mark and counts a moved root at its block at the mark. The
// logs past the mark carry those changes. A stored block then keeps holders
// minus one, one being implied, a stored block with none goes on the free
// queue at the up log's end, and a named block the Volume does not store
// keeps all its holders, since the put that stores it brings the holder its
// record implies.
//
// Invariant: no free runs until Grace has passed since the mark
// (Collector.freeable). A root moved off a block before the mark logged no
// down, which would have made the block wait Grace. A reader that saw the
// block may still be about to pin it. The settle's flip waits the same way,
// since that reader's sight is no seed of its walk.
//
// It refuses with ErrAdoptUnknown, returning the Volume to unadopted, when a
// root or a stored block references a block stored without a child list. It
// counts child lists an older store format left unverified as they are: such a
// list may lack a child, which then counts too few holders, and the settle
// generation keeps those blocks, as Collector describes.
//
// Each slice's transaction moves the Volume's adoption cursor
// (LivenessState.adopt_cursor) past the records it counted, beside their
// counts, so the cursor and the counts always agree. An adoption that is
// interrupted, by its context or a crash, leaves the Volume adopting at its
// cursor, and the next Adopt takes the run over under its own name and
// continues strictly after the cursor: the marks and logs since the mark
// cover every Land between the slices. One that fails returns the Volume to
// unadopted and deletes what it wrote, and the next Adopt starts over and
// reaches the same counts. A new run first claims the unadopted Volume under
// its name, clears only while its claim stands, and marks it adopting only
// from its own claim. Every later transaction of a run refuses to write
// unless the Volume is still adopting in that run. A run another claimed,
// took over or superseded writes nothing more and returns
// ErrAdoptSuperseded.
//
// Adoption counts only child lists and named roots. A block that older code
// held another way, such as through a bucket's ownership, has no holder here,
// so adopt a Volume only once every writer that uses it holds what it needs
// under named roots.
func Adopt(ctx context.Context, store Store, now func() time.Time) (AdoptResult, error) {
	// Take over an adoption in progress, report an adopted Volume after
	// deleting what a finished adoption may have left, or claim it unadopted
	// for a new run.
	var res AdoptResult
	run := ulid.NewULID()
	start, owner, err := claimAdoption(ctx, store, run, true)
	if err != nil {
		return res, err
	}
	switch start {
	case adoptAdopted:
		res.Already = true
		return res, clearMarks(ctx, store, owner)
	case adoptClaimed:
		if err := markAdopting(ctx, store, run, now); err != nil {
			return res, err
		}
	}

	// Count the holders, refuse a block stored without a child list, and
	// settle the stored blocks' counts, marking the Volume adopted.
	a := &adoption{store: store, run: run, res: &res}
	a.watch, _ = store.(AdoptWatcher)
	if s, ok := store.(AdoptStrictness); ok {
		a.strict = s.AdoptStrictListless()
	}
	if err := a.count(ctx); err != nil {
		return res, abandonAdopt(ctx, store, run, err)
	}

	// Delete the run's marks.
	return res, clearMarks(ctx, store, run)
}

// clearMarks deletes the born and moved-root marks of run once it marked the
// Volume adopted, stopping, deleting nothing more, once the Volume leaves
// that state: a newer run's marks are not run's to delete, and its settle
// counts a born block as old without its mark.
func clearMarks(ctx context.Context, store Store, run string) error {
	adopted := func(state *LivenessState) bool {
		return state.GetAdoption() == Adoption_ADOPTION_ADOPTED && state.GetAdoptionRun() == run
	}
	return clearKinds(ctx, store, adopted, kindAdoptBorn, kindAdoptRoot)
}

// markAdopting clears what an earlier run and the logs left while run's
// claim stands, then marks the Volume adopting in run with a fresh cursor,
// starting fresh logs.
func markAdopting(ctx context.Context, store Store, run string, now func() time.Time) error {
	// Clear while the claim stands.
	if err := clearRun(ctx, store, run); err != nil {
		return err
	}

	// Mark the Volume adopting from the claim.
	return store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Refuse a lost claim.
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		if !claimedBy(state, run) {
			return ErrAdoptSuperseded
		}

		// Start the run at the first record of its first pass.
		state.Adoption = Adoption_ADOPTION_ADOPTING
		state.AdoptionRun = run
		state.AdoptCursor = &AdoptCursor{Run: run}
		state.UpCursor, state.DownCursor = state.GetUpSeq(), state.GetDownSeq()
		state.AdoptAtUnixMilli = now().UnixMilli()
		return rec.SetState(ctx, state)
	})
}

// inRun returns the state of a Volume still adopting in run, whose cursor
// run wrote or took over, or ErrAdoptSuperseded.
func inRun(ctx context.Context, rec *Records, run string) (*LivenessState, error) {
	state, err := rec.GetState(ctx)
	if err != nil {
		return nil, err
	}
	if state.GetAdoption() != Adoption_ADOPTION_ADOPTING || state.GetAdoptionRun() != run || !ownCursor(state) {
		return nil, ErrAdoptSuperseded
	}
	return state, nil
}

// ownCursor reports whether state carries a cursor written by the run the state
// identifies.
func ownCursor(state *LivenessState) bool {
	cur := state.GetAdoptCursor()
	return cur != nil && cur.GetRun() == state.GetAdoptionRun()
}

// ResetAdoption returns a Volume an adoption left adopting to unadopted,
// dropping its cursor, so it logs nothing more. A Volume whose collector
// does not free calls it when it opens: no background adoption takes the
// run over there, and the switch that turns frees on returns the Volume to
// unadopted anyway.
func ResetAdoption(ctx context.Context, store Store) error {
	_, _, err := claimAdoption(ctx, store, "", false)
	return err
}

// SetFrees records whether the collector's frees are on, as a writable open
// does, and returns the state it leaves. Turning them on is the switch: the
// same write returns the Volume to unadopted, adopted or not, ending any
// adoption or release in progress, so the next adoption counts every holder
// again before the first free. That recount gives each named block without
// a list one holder more than its namers, a hole no audit recorded included,
// so the hole's next put leaves it held. Turning them off writes only the
// field: the collector then frees nothing, and the next switch-on counts
// again over whatever was written meanwhile. A stored switch whose frees
// mark is stale reads as off (Records.GetState), so a write by a build that
// knew nothing of the switch also makes the next switch-on count again.
func SetFrees(ctx context.Context, store Store, frees bool) (*LivenessState, error) {
	var state *LivenessState
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Read the state. A switch already as asked writes nothing.
		var err error
		state, err = rec.GetState(ctx)
		if err != nil || state.GetFrees() == frees {
			return err
		}

		// Record the switch, and on switching on return to unadopted.
		state.Frees = frees
		if frees {
			state.Adoption = Adoption_ADOPTION_UNADOPTED
			state.AdoptionRun = ""
			state.AdoptCursor = nil
			state.Release = nil
		}
		return rec.SetState(ctx, state)
	})
	return state, err
}

// adoptStart is the state in which an Adopt finds the Volume.
type adoptStart int

const (
	// adoptClaimed is a Volume claimed unadopted under the run.
	adoptClaimed adoptStart = iota
	// adoptResumed is a Volume adopting at its cursor, taken over by the run.
	adoptResumed
	// adoptAdopted is an adopted Volume, left as it was.
	adoptAdopted
)

// claimAdoption claims a Volume that is not adopted for run, superseding any
// run that marked or claimed it, and reports where it started. With resume
// set it takes over an adoption in progress at its cursor, keeping its
// mark, logs and counts, under run's name. Otherwise it returns that Volume
// to unadopted. A claim drops the cursor and ends any release in progress.
// An empty run claims the Volume for none. It returns the run that owns the
// Volume after it: run, or for an adopted Volume the run that adopted it.
func claimAdoption(ctx context.Context, store Store, run string, resume bool) (adoptStart, string, error) {
	var start adoptStart
	var owner string
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Leave an adopted Volume.
		start, owner = adoptClaimed, run
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		if state.GetAdoption() == Adoption_ADOPTION_ADOPTED {
			start, owner = adoptAdopted, state.GetAdoptionRun()
			return nil
		}

		// Take over an adoption in progress at its cursor. A cursor
		// that does not identify the run in progress starts over: a
		// build without the cursor claimed the Volume since and kept
		// the field unread.
		if resume && state.GetAdoption() == Adoption_ADOPTION_ADOPTING && ownCursor(state) {
			start = adoptResumed
			state.AdoptionRun = run
			state.AdoptCursor.Run = run
			return rec.SetState(ctx, state)
		}

		// Claim it, ending any release in progress: the run recounts every
		// holder, and the claim's clear deletes the release pages.
		if claimedBy(state, run) {
			return nil
		}
		state.Adoption = Adoption_ADOPTION_UNADOPTED
		state.AdoptionRun = run
		state.AdoptCursor = nil
		state.Release = nil
		return rec.SetState(ctx, state)
	})
	return start, owner, err
}

// abandonAdopt ends run after it failed or was interrupted, and returns
// cause. An interrupted run writes nothing: the Volume stays adopting at the
// cursor its last slice committed, and the next Adopt takes it over, so a
// Close that cancels a large adoption neither waits for a cleanup nor loses
// the counting done. A failed run returns the Volume to unadopted, dropping
// its cursor, and deletes the counts, queue and marks it wrote. It touches
// nothing once another run holds the Volume: a run superseded it, and the
// records are that run's.
func abandonAdopt(ctx context.Context, store Store, run string, cause error) error {
	// Leave an interrupted run at its cursor.
	if ctx.Err() != nil {
		return cause
	}

	// Mark the Volume unadopted, abandoned by run, while run still holds it.
	var ours bool
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Leave a Volume another run holds.
		state, err := inRun(ctx, rec, run)
		if errors.Is(err, ErrAdoptSuperseded) {
			return nil
		}
		if err != nil {
			return err
		}
		ours = true
		state.Adoption = Adoption_ADOPTION_UNADOPTED
		state.AdoptCursor = nil
		return rec.SetState(ctx, state)
	})

	// Delete what the run wrote, stopping once another run starts.
	if err == nil && ours {
		err = clearRun(ctx, store, run)
	}
	if err != nil {
		return errors.Wrapf(cause, "and returning the volume to unadopted failed: %v", err)
	}
	return cause
}

// adoption is the state of one Adopt call.
type adoption struct {
	// store is the Volume.
	store Store
	// run identifies the adoption's run.
	run string
	// res is the result.
	res *AdoptResult
	// watch follows the run's progress, or is nil.
	watch AdoptWatcher
	// strict refuses every holder of a block stored without a child list,
	// as AdoptStrictness describes.
	strict bool
	// slices counts the slices the run handled.
	slices uint64
}

// count runs the adoption's passes from the cursor: it counts every holder
// into the count records, then settles each stored block's count, marking
// the Volume adopted, or refuses when a holder references a block stored
// without a child list.
func (a *adoption) count(ctx context.Context) error {
	// Count each root at the block it held when the adoption began.
	err := a.pass(ctx, AdoptPhase_ADOPT_PHASE_ROOTS, a.countRoots, func(_ *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) error {
		cur.Phase = AdoptPhase_ADOPT_PHASE_CHILDREN
		return nil
	})
	if err != nil {
		return err
	}

	// Count the children of each block stored when the adoption began.
	err = a.pass(ctx, AdoptPhase_ADOPT_PHASE_CHILDREN, a.countChildren, func(_ *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) error {
		cur.Phase = AdoptPhase_ADOPT_PHASE_SETTLE
		return nil
	})
	if err != nil {
		return err
	}

	// Settle each stored block: one holder is implied, and a block with none
	// is at zero with children that count it, on the free queue, so the free
	// releases them. The settle also notes each holder of a block stored
	// without a child list, and the last slice refuses when there is one, or
	// marks the Volume adopted.
	return a.pass(ctx, AdoptPhase_ADOPT_PHASE_SETTLE, a.settleLists, func(rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) error {
		// Refuse when a holder references a block stored without a
		// child list, unless the counts prove every such holder unheld.
		if err := a.refuseUnknown(ctx, rec, blocks, state, cur); err != nil {
			return err
		}

		// Cap the pop mark clearRun raised at the up log's end. The recount
		// gave each block it left at zero the up log's end when it settled
		// that block as its ripe sequence, no later than the end now, so the
		// capped mark still covers each, while a block that dies later
		// cannot hold the flip. The recount returned each unverified child
		// of a list written from content to the front, and only a pop at the
		// child's later ripe sequence takes it off, which raises the mark
		// past its parent again.
		if err := rec.capPopMark(ctx, state.GetUpSeq()); err != nil {
			return err
		}
		state.Adoption = Adoption_ADOPTION_ADOPTED
		state.AdoptCursor = nil
		return nil
	})
}

// adoptSlice handles the records of one pass after the cursor's key in one
// slice's transaction, adding what it counts to cur, and returns the last
// key it handled and whether more may follow.
type adoptSlice func(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) ([]byte, bool, error)

// adoptEnd ends a pass in its last slice's transaction: it moves the cursor
// to the next phase, or refuses or finishes the adoption.
type adoptEnd func(rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) error

// pass runs the slices of phase p from the cursor while the run holds the
// Volume, sliceRecords records per transaction, yielding to waiting writers
// between them. Each slice's transaction moves the cursor past the records
// it handled, in the state record it writes beside their counts. The last
// slice calls end, which moves the cursor on, refuses or finishes, in the same
// transaction. A cursor past p skips the pass.
func (a *adoption) pass(ctx context.Context, p AdoptPhase, slice adoptSlice, end adoptEnd) error {
	_, err := eachSlice(ctx, a.store.Update, struct{}{}, nil, func(rec *Records, blocks block.StoreOps, _ struct{}) (struct{}, bool, error) {
		// Read the cursor while the run holds the Volume.
		state, err := inRun(ctx, rec, a.run)
		if err != nil {
			return struct{}{}, false, err
		}
		cur := state.GetAdoptCursor()
		if cur.GetPhase() != p {
			return struct{}{}, false, nil
		}

		// Handle the slice, then move the cursor past it, or end the pass.
		last, more, err := slice(ctx, rec, blocks, state, cur)
		if err != nil {
			return struct{}{}, false, err
		}
		if more {
			cur.After = last
		} else {
			cur.After = nil
			if err := end(rec, blocks, state, cur); err != nil {
				a.report(cur)
				return struct{}{}, false, err
			}
		}
		a.report(cur)
		a.progress(p)
		return struct{}{}, more, rec.SetState(ctx, state)
	})
	return err
}

// report copies what the cursor counted into the result.
func (a *adoption) report(cur *AdoptCursor) {
	// Copy the counters the cursor carries across runs.
	a.res.Blocks = cur.GetBlocks()
	a.res.Roots = cur.GetRoots()
	a.res.Counted = cur.GetCounted()
	a.res.Queued = cur.GetQueued()
	a.res.Unknown = cur.GetUnknown()
}

// progress tells the watcher that the run handled a slice of phase p.
func (a *adoption) progress(p AdoptPhase) {
	a.slices++
	if a.watch != nil {
		a.watch.AdoptProgress(AdoptProgress{Phase: p, Slices: a.slices, Blocks: a.res.Blocks, Queued: a.res.Queued})
	}
}

// countChildren counts a holder of each child of the blocks of the next
// child lists, skipping a block born since the adoption began.
func (a *adoption) countChildren(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) ([]byte, bool, error) {
	return scanLists(ctx, rec, cur.GetAfter(), func(sl *listSlice) error {
		// Read the generation once for the slice.
		gen, err := rec.generation(ctx)
		if err != nil {
			return err
		}
		h := make(holds)
		for _, r := range sl.recs {
			// Skip a block born since the adoption began.
			ref, born, err := listed(r, &sl.born)
			if err != nil {
				return err
			}
			if born {
				continue
			}

			// Count a holder of each child. While Open a list
			// written from content returns each unverified child to
			// the settle's front: the free proof may have popped
			// the child while a short list left it Dead, and once
			// this recount holds it again the walk must verify it
			// before the flip, or the sweep deletes it.
			returns := listMarked(r.value) && gen == Generation_GENERATION_OPEN
			for packed := listKeys(r.value); len(packed) != 0; {
				key, ok := nextBlockKey(packed)
				if !ok {
					return errors.Wrapf(errBadBlockKey, "child list of %s", ref.MarshalString())
				}
				packed = packed[len(key):]
				h.add(key, returns)
			}
		}
		return a.hold(ctx, rec, h)
	})
}

// settleLists settles the blocks of the next child list and hole records,
// in key order. A hole has no list, but the count gave it the holders the
// lists reference it with, so its record is a tally too. Settled behind the
// cursor, the record reads right when a put refills the hole later. It reads
// each block's tally from the count records it scans beside them, and a count
// record with neither a list nor a hole is a holder of an unlisted block,
// which unlisted notes.
func (a *adoption) settleLists(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) ([]byte, bool, error) {
	// Read the next records of each kind: the next of their union are among
	// them. A Volume holds no hole but after damage, so the hole scan is one
	// seek that finds nothing.
	var scans [3][]adoptRecord
	for i, kind := range []byte{kindChildren, kindHole, kindCount} {
		recs, err := rec.scanAfter(ctx, kind, cur.GetAfter(), sliceRecords)
		if err != nil {
			return nil, false, err
		}
		scans[i] = recs
	}
	lists, holes, counts := scans[0], scans[1], scans[2]

	// Read the birth marks of the slice's range: through the smallest last
	// key of a scan that may have more, past which no step reaches, or to
	// the kind's end.
	var through []byte
	for _, recs := range scans {
		if len(recs) == sliceRecords && (through == nil || bytes.Compare(recs[len(recs)-1].key, through) < 0) {
			through = recs[len(recs)-1].key
		}
	}
	born, err := rec.scanThrough(ctx, kindAdoptBorn, cur.GetAfter(), through)
	if err != nil {
		return nil, false, err
	}

	// Settle the smallest, in key order, with the tally of its count record,
	// and gather the count records the lists and holes lack. Each step takes
	// at most one record of each kind, so no scan runs out before the last
	// step while records it did not read may sort below the others.
	var last []byte
	var lacking []adoptRecord
	for n := 0; n != sliceRecords; n++ {
		// Take the smallest of the list and hole heads, unless a count
		// record sorts below both. A block has a list or a hole record,
		// never both: the audit records a hole only for a block without a
		// list, and each writer of a list deletes its hole record in the
		// same transaction.
		hole := len(holes) != 0 && (len(lists) == 0 || bytes.Compare(holes[0].key, lists[0].key) < 0)
		next := &lists
		if hole {
			next = &holes
		}
		if len(counts) != 0 && (len(*next) == 0 || bytes.Compare(counts[0].key, (*next)[0].key) < 0) {
			lacking, last, counts = append(lacking, counts[0]), counts[0].key, counts[1:]
			continue
		}
		if len(*next) == 0 {
			return last, false, a.unlisted(ctx, blocks, cur, lacking)
		}
		r := (*next)[0]
		*next = (*next)[1:]

		// Settle it with its tally.
		var tally []byte
		if len(counts) != 0 && bytes.Equal(counts[0].key, r.key) {
			tally, counts = counts[0].value, counts[1:]
		}
		if err := a.settle(ctx, rec, state, cur, r, hole, tally, &born); err != nil {
			return nil, false, err
		}
		last = r.key
	}
	return last, true, a.unlisted(ctx, blocks, cur, lacking)
}

// unlisted adds to cur's unknown the holders the count records of lacking
// give each block the Volume stores, which has no child list: the children
// the block references hold nothing, so the adoption refuses. A block it does
// not store is missing and holds nothing either way.
func (a *adoption) unlisted(ctx context.Context, blocks block.StoreOps, cur *AdoptCursor, lacking []adoptRecord) error {
	// Read whether each block is stored in one batch.
	if len(lacking) == 0 {
		return nil
	}
	refs := make([]*block.BlockRef, len(lacking))
	for i, r := range lacking {
		ref, rest, err := ParseBlockKey(r.key)
		if err != nil || len(rest) != 0 {
			return errBadBlockKey
		}
		refs[i] = ref
	}
	found, err := blocks.GetBlockExistsBatch(ctx, refs)
	if err != nil {
		return err
	}

	// Note the holders of each stored block.
	for i, ok := range found {
		if !ok {
			continue
		}
		n, err := parseCount(lacking[i].value)
		if err != nil {
			return err
		}
		cur.Unknown += n
		a.res.UnknownSample = sample(a.res.UnknownSample, refs[i])
	}
	return nil
}

// refuseUnknown refuses the adoption with ErrAdoptUnknown when the settle
// noted a holder of a block stored without a child list that the counts do
// not prove unheld, as AdoptStrictness describes, and otherwise notes in the
// result how many holders it ignored. It runs in the settle's last
// transaction, after every count record settled.
func (a *adoption) refuseUnknown(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) error {
	// Pass a Volume without such a holder.
	unknown := cur.GetUnknown()
	if unknown == 0 {
		return nil
	}

	// Prove the holders unheld unless strict, and refuse unless the proof
	// covers every one.
	var ignored uint64
	if !a.strict {
		var err error
		if ignored, err = garbageHolds(ctx, rec, blocks, state); err != nil {
			return err
		}
	}
	a.res.Ignored = ignored
	if ignored != unknown {
		return errors.Wrapf(ErrAdoptUnknown, "%d holders, %d proven unheld, sample %v", unknown, ignored, a.res.UnknownSample)
	}
	return nil
}

// garbageBudget bounds the records one garbage proof reads in the settle's
// last transaction: the up log's keys since the mark, the queue entries, the
// child lists it releases, and four records of each block those lists name.
// A proof that needs more keeps the refusal, so the transaction holds the
// writer about as long as a few settle slices.
const garbageBudget = 16 * sliceRecords

// Invariant: adopt ignores a hold only from a block proven unheld by roots,
// leases and listed parents; it never consults walk reach.
//
// garbageHolds returns how many holders of blocks stored without a child
// list the adoption's own counts prove unheld. A listed block is unheld when
// the settle left it at zero, so no root in any bucket, leased or not, and no
// listed parent holds it, and Land logged no up for it since the mark: the
// queue holds it. A listed block is also unheld once the lists of unheld
// blocks give it as many downs as its settled count, so the proof releases
// the queue's lists through such chains, in rounds, as the collector's frees
// would, and writes nothing. The graph is content-addressed, so a chain ends.
// A block stored without a child list keeps its count as a plain tally, and
// its holders are proven unheld when its downs equal that tally.
//
// Any doubt counts every holder as live: a Sweeping generation, whose counts
// two kinds of record hold; a block born or given an up since the mark, whose
// holders the logs hold; more downs than a count holds; or a proof past
// garbageBudget. The downs Land logged since the mark are left out, which
// only keeps holders.
func garbageHolds(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState) (uint64, error) {
	// Doubt the counts while Sweeping.
	gen, err := rec.generation(ctx)
	if err != nil || gen == Generation_GENERATION_SWEEPING {
		return 0, err
	}

	// Read the blocks with an up since the mark, and seed the proof with the
	// queue's unheld blocks.
	p := &garbageProof{
		rec:    rec,
		budget: garbageBudget,
		upped:  make(map[string]struct{}),
		info:   make(map[string]garbageBlock),
		downs:  make(map[string]uint64),
		pushed: make(map[string]struct{}),
	}
	frontier, ok, err := p.seed(ctx, state.GetUpCursor())
	if err != nil || !ok {
		return 0, err
	}

	// Release the lists of each round's unheld blocks, and take the blocks
	// they leave unheld into the next round.
	for len(frontier) != 0 {
		if frontier, ok, err = p.round(ctx, frontier); err != nil || !ok {
			return 0, err
		}
	}
	return p.unlistedHolds(ctx, blocks)
}

// garbageProof is the state of one garbageHolds proof.
type garbageProof struct {
	// rec reads the records of the settle's last transaction.
	rec *Records
	// budget is the records the proof may still read.
	budget int
	// upped holds the key of each block Land logged an up for since the
	// mark.
	upped map[string]struct{}
	// info holds the records the proof read of each block, by key.
	info map[string]garbageBlock
	// downs counts the holders the unheld blocks' lists give each block, by
	// key, one per list entry.
	downs map[string]uint64
	// pushed holds the key of each listed block the proof found unheld.
	pushed map[string]struct{}
}

// garbageBlock is the records a garbage proof read of one block.
type garbageBlock struct {
	// state is what the block's records say of its holders.
	state garbageState
	// count is the count record's value, valid when counted.
	count []byte
	// counted reports a count record.
	counted bool
}

// garbageState is what a block's records say of its holders to a garbage
// proof.
type garbageState int

// The zero state is garbageLogged, so a block the proof never read counts as
// doubt.
const (
	// garbageLogged is a block born or given an up since the mark, whose
	// holders the logs hold beside its count.
	garbageLogged garbageState = iota
	// garbageListed is a block with a child list, whose settled count holds
	// its holders.
	garbageListed
	// garbageListless is a block with neither a child list nor a hole
	// record, whose count is the plain tally of its holders.
	garbageListless
	// garbageHole is a block with a hole record, which the Volume does not
	// store.
	garbageHole
)

// spend takes n reads from the budget, reporting false, and taking none,
// when the budget lacks them.
func (p *garbageProof) spend(n int) bool {
	if n > p.budget {
		return false
	}
	p.budget -= n
	return true
}

// seed reads the keys of the up log from seq from on, then returns the
// queue's blocks that are listed, unborn and without an up, at a zero
// count, or false when the budget runs out.
func (p *garbageProof) seed(ctx context.Context, from uint64) ([][]byte, bool, error) {
	// Read the ups.
	ok := true
	err := p.rec.scanUps(ctx, from, func(_ uint64, keys []byte) (bool, error) {
		var n int
		err := eachKey(keys, func(key []byte) error {
			n++
			p.upped[string(key)] = struct{}{}
			return nil
		})
		ok = p.spend(n)
		return ok, err
	})
	if err != nil || !ok {
		return nil, false, err
	}

	// Read the queue.
	var queued [][]byte
	err = p.rec.scanQueue(ctx, nil, func(_ uint64, ref *block.BlockRef) (bool, error) {
		ok = p.spend(1)
		queued = append(queued, BlockKey(ref))
		return ok, nil
	})
	if err != nil || !ok {
		return nil, false, err
	}
	return p.unheld(ctx, queued)
}

// round releases the child lists of frontier, giving each child a down per
// entry, and returns the listed children it leaves unheld, or false on
// doubt or when the budget runs out.
func (p *garbageProof) round(ctx context.Context, frontier [][]byte) ([][]byte, bool, error) {
	// Read the lists in one batch.
	if !p.spend(len(frontier)) {
		return nil, false, nil
	}
	reads := make([][]byte, len(frontier))
	for i, key := range frontier {
		reads[i] = p.rec.key(kindChildren, key)
	}
	lists, found, err := kvtx.GetBatch(ctx, p.rec.tx, reads)
	if err != nil {
		return nil, false, err
	}

	// Give each child its down. Each frontier block is listed, as the proof
	// read it, in the same transaction.
	touched := make(map[string]struct{})
	for i, value := range lists {
		if !found[i] {
			return nil, false, nil
		}
		err := eachKey(listKeys(value), func(key []byte) error {
			p.downs[string(key)]++
			touched[string(key)] = struct{}{}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
	}

	// Find the children left unheld.
	keys := make([][]byte, 0, len(touched))
	for _, key := range slices.Sorted(maps.Keys(touched)) {
		keys = append(keys, []byte(key))
	}
	return p.unheld(ctx, keys)
}

// unheld reads the records of keys the proof has not read, and returns the
// listed, unborn blocks without an up among them whose downs equal their
// settled count, each once, or false on doubt or when the budget runs out.
func (p *garbageProof) unheld(ctx context.Context, keys [][]byte) ([][]byte, bool, error) {
	// Read the blocks' records.
	if ok, err := p.read(ctx, keys); err != nil || !ok {
		return nil, false, err
	}

	// Take each listed block whose downs reach its count.
	var out [][]byte
	for _, key := range keys {
		b := p.info[string(key)]
		if b.state != garbageListed {
			continue
		}
		holders := uint64(1)
		if b.counted {
			var err error
			if holders, _, err = decodeHolders(b.count); err != nil {
				return nil, false, err
			}
		}
		downs := p.downs[string(key)]
		if downs > holders {
			return nil, false, nil
		}
		if _, done := p.pushed[string(key)]; downs == holders && !done {
			p.pushed[string(key)] = struct{}{}
			out = append(out, key)
		}
	}
	return out, true, nil
}

// read reads the count, list, birth and hole records of the keys the proof
// has not read, four batches of reads, or reports false when the budget
// lacks them.
func (p *garbageProof) read(ctx context.Context, keys [][]byte) (bool, error) {
	// Gather the keys not read yet.
	var fresh [][]byte
	for _, key := range keys {
		if _, ok := p.info[string(key)]; !ok {
			fresh = append(fresh, key)
		}
	}
	if len(fresh) == 0 {
		return true, nil
	}
	if !p.spend(4 * len(fresh)) {
		return false, nil
	}

	// Read each kind in one batch.
	var values [4][][]byte
	var found [4][]bool
	for i, kind := range []byte{kindCount, kindChildren, kindAdoptBorn, kindHole} {
		reads := make([][]byte, len(fresh))
		for j, key := range fresh {
			reads[j] = p.rec.key(kind, key)
		}
		var err error
		if values[i], found[i], err = kvtx.GetBatch(ctx, p.rec.tx, reads); err != nil {
			return false, err
		}
	}

	// Note each block's records and the state they give it.
	for j, key := range fresh {
		state := garbageListless
		_, up := p.upped[string(key)]
		switch {
		case found[2][j] || up:
			state = garbageLogged
		case found[1][j]:
			state = garbageListed
		case found[3][j]:
			state = garbageHole
		}
		p.info[string(key)] = garbageBlock{state: state, count: values[0][j], counted: found[0][j]}
	}
	return true, nil
}

// unlistedHolds returns the holders the proof's downs account for of the
// blocks stored without a child list: a block's whole plain tally when its
// downs equal it, and nothing for a block with holders beyond them. A block
// born or given an up since the mark, or a hole, counts nothing, and so does
// one the Volume does not store, whose holders the settle did not note. It
// returns zero on doubt.
func (p *garbageProof) unlistedHolds(ctx context.Context, blocks block.StoreOps) (uint64, error) {
	// Gather the unlisted blocks with downs.
	var keys []string
	var refs []*block.BlockRef
	for _, key := range slices.Sorted(maps.Keys(p.downs)) {
		b := p.info[key]
		if b.state != garbageListless {
			continue
		}
		if !b.counted {
			return 0, nil
		}
		ref, rest, err := ParseBlockKey([]byte(key))
		if err != nil || len(rest) != 0 {
			return 0, errBadBlockKey
		}
		keys, refs = append(keys, key), append(refs, ref)
	}
	if len(refs) == 0 || !p.spend(len(refs)) {
		return 0, nil
	}

	// Sum the tallies of the stored ones the downs cover.
	stored, err := blocks.GetBlockExistsBatch(ctx, refs)
	if err != nil {
		return 0, err
	}
	var ignored uint64
	for i, key := range keys {
		if !stored[i] {
			continue
		}
		n, err := parseCount(p.info[key].count)
		if err != nil {
			return 0, err
		}
		switch downs := p.downs[key]; {
		case downs > n:
			return 0, nil
		case downs == n:
			ignored += n
		}
	}
	return ignored, nil
}

// listSlice is one slice of the child list records the count reads, with
// the adoption's birth marks of the slice's key range.
type listSlice struct {
	// recs are the child list records, in key order.
	recs []adoptRecord
	// born is the birth marks in the range, which listed walks once.
	born sortedRecords
}

// scanLists calls fn with up to sliceRecords child list records after the
// key after, in key order, beside the birth marks of their range, and
// returns the last key and whether more may follow. Two range scans replace
// a point read of each record's mark.
func scanLists(ctx context.Context, rec *Records, after []byte, fn func(sl *listSlice) error) ([]byte, bool, error) {
	// Read the slice's lists.
	recs, err := rec.scanAfter(ctx, kindChildren, after, sliceRecords)
	if err != nil || len(recs) == 0 {
		return nil, false, err
	}
	last, more := recs[len(recs)-1].key, len(recs) == sliceRecords

	// Read the birth marks of the slice's range, to the kind's end for the
	// pass's last slice.
	sl := &listSlice{recs: recs}
	var through []byte
	if more {
		through = last
	}
	if sl.born, err = rec.scanThrough(ctx, kindAdoptBorn, after, through); err != nil {
		return nil, false, err
	}
	if err := fn(sl); err != nil {
		return nil, false, err
	}
	return last, more, nil
}

// settle writes the holders the count gave the block of the list or hole
// record r, as its count record's value tally holds them, or settles it at
// zero on the free queue, ripe at the up log's end in state, when it has
// none. It skips a block born since the adoption began, which the birth
// marks born of the slice's range identify. A hole no holder references is
// forgotten: its count and hole records go, and a later put of it is a
// birth.
func (a *adoption) settle(ctx context.Context, rec *Records, state *LivenessState, cur *AdoptCursor, r adoptRecord, hole bool, tally []byte, born *sortedRecords) error {
	// Skip a block born since the adoption began.
	ref, marked, err := listed(r, born)
	if err != nil || marked {
		return err
	}

	// Write the holders of a block a holder references, and forget a hole
	// none references.
	cur.Blocks++
	var n uint64
	if tally != nil {
		if n, err = parseCount(tally); err != nil {
			return err
		}
	}
	if hole && n == 0 {
		if err := rec.tx.Delete(ctx, rec.key(kindHole, r.key)); err != nil {
			return err
		}
		return rec.SetHolders(ctx, ref, 1, 0)
	}
	if n != 0 {
		if n > 1 {
			cur.Counted++
		}
		return rec.SetHolders(ctx, ref, n, 0)
	}

	// Settle a block no holder references at zero, ripe at the up log's
	// end.
	cur.Queued++
	ripe := state.GetUpSeq()
	if err := rec.SetHolders(ctx, ref, 0, ripe); err != nil {
		return err
	}
	return rec.enqueue(ctx, ripe, BlockKey(ref))
}

// countRoots counts each name after the cursor's that held a root when the
// adoption began at the block it held then. It scans the root table and the
// moved roots' marks as one sequence of names in key order, so it reads each
// name once: a name a Land moved before the scan reached it has a mark
// holding its starting block, and one moved after had none to read, so the
// scan read its starting block from the table.
func (a *adoption) countRoots(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) ([]byte, bool, error) {
	// Read the next names of either kind.
	names, err := rec.scanNamesAfter(ctx, cur.GetAfter(), sliceRecords, kindRoot, kindAdoptRoot)
	if err != nil || len(names) == 0 {
		return nil, false, err
	}
	h := make(holds)
	for _, name := range names {
		// Read the starting block from the mark, or else the table.
		start, moved, err := rec.tx.Get(ctx, rec.key(kindAdoptRoot, name))
		if err != nil {
			return nil, false, err
		}
		if !moved {
			value, _, err := rec.tx.Get(ctx, rec.key(kindRoot, name))
			if err != nil {
				return nil, false, err
			}
			entry := &RootEntry{}
			if err := entry.UnmarshalVT(value); err != nil {
				return nil, false, err
			}
			start = entry.GetHeld()
		}

		// Count the holder of a name that held a block. An attested name holds
		// none.
		if len(start) != 0 {
			if _, rest, err := ParseBlockKey(start); err != nil || len(rest) != 0 {
				return nil, false, errBadBlockKey
			}
			cur.Roots++
			h.add(start, false)
		}
	}
	if err := a.hold(ctx, rec, h); err != nil {
		return nil, false, err
	}
	return names[len(names)-1], len(names) == sliceRecords, nil
}

// listed returns the block of a list or hole record r, asked in key order,
// and whether Land gave birth to it since the mark, as the birth marks born
// of its range say, so its holders come from the logs and the adoption
// neither counts its children nor settles it.
func listed(r adoptRecord, born *sortedRecords) (*block.BlockRef, bool, error) {
	ref, rest, err := ParseBlockKey(r.key)
	if err != nil || len(rest) != 0 {
		return nil, false, errBadBlockKey
	}
	_, marked := born.find(r.key)
	return ref, marked, nil
}

// holds is the holders one slice of the count gives each block, by block
// key, so the slice reads each block's count and list once, in key order.
type holds map[string]holding

// holding is the holders a slice gives one block, and whether one of them
// returns it to the front: a list written from content while Open.
type holding struct {
	n    uint64
	open bool
}

// add counts one holder of the block at key.
func (h holds) add(key []byte, open bool) {
	e := h[string(key)]
	e.n++
	e.open = e.open || open
	h[string(key)] = e
}

// hold adds the holders h counts to the count records. While Open a block a
// holder opens returns to the front unless its list is from content: the
// free proof may have popped it while it was Dead, and the walk must verify
// it before the flip. It reads the counts, and the lists of the opened
// blocks, in a batch each in key order, so a slice costs batched reads
// rather than a random point read per holder. The settle finds a holder of
// a block stored without a child list.
func (a *adoption) hold(ctx context.Context, rec *Records, h holds) error {
	// Order the blocks by key.
	keys := slices.Sorted(maps.Keys(h))
	if len(keys) == 0 {
		return nil
	}

	// Add the holders to the counts, read in one batch.
	reads := make([][]byte, len(keys))
	for i, key := range keys {
		reads[i] = rec.key(kindCount, []byte(key))
	}
	counts, counted, err := kvtx.GetBatch(ctx, rec.tx, reads)
	if err != nil {
		return err
	}
	var opened []string
	for i, key := range keys {
		var n uint64
		if counted[i] {
			if n, err = parseCount(counts[i]); err != nil {
				return err
			}
		}
		if err := rec.tx.Set(ctx, reads[i], binary.AppendUvarint(nil, n+h[key].n)); err != nil {
			return err
		}
		if h[key].open {
			opened = append(opened, key)
		}
	}

	// Return each opened block with a list not from content to the front,
	// its list read in one batch.
	if len(opened) == 0 {
		return nil
	}
	reads = reads[:len(opened)]
	for i, key := range opened {
		reads[i] = rec.key(kindChildren, []byte(key))
	}
	lists, listed, err := kvtx.GetBatch(ctx, rec.tx, reads)
	if err != nil {
		return err
	}
	for i, key := range opened {
		if listed[i] && !listMarked(lists[i]) {
			if err := rec.addFront(ctx, []byte(key)); err != nil {
				return err
			}
		}
	}
	return nil
}

// parkKinds and adoptionKinds are the kinds of record an adoption writes or
// replaces, which it clears before it counts the lists and after a failed
// run. parkKinds are the parked records, which clearRun takes out of the run
// as it deletes them. adoptionKinds are the rest: the counts, free queue, the
// up and down logs, its marks, release pages, the record that a recount is
// due, and the counts the settle froze at the flip.
var (
	parkKinds     = []byte{kindParked, kindReleased}
	adoptionKinds = []byte{
		kindCount, kindQueue, kindUpLog, kindDownLog,
		kindAdoptBorn, kindAdoptRoot, kindReleasePage, kindRewritten, kindUnmarkedCount,
	}
)

// claimedBy reports whether state is unadopted under run's claim.
func claimedBy(state *LivenessState, run string) bool {
	return state.GetAdoption() == Adoption_ADOPTION_UNADOPTED && state.GetAdoptionRun() == run
}

// clearRun takes each parked block out of the run, deleting its parked
// record in the same transaction, then deletes every record of the
// adoptionKinds, stopping, deleting nothing more, once the Volume leaves
// run's claim. Land writes none of them while the Volume is unadopted, so the
// clear ends with none left. A parked block is in the run, as Records.park
// describes, and the recount may find it held, so it leaves the run with its
// parked record; if it is Dead again, the free parks it again. Taking a page
// out of the run and deleting its records in one transaction reads each
// parked page once, and leaves no parked record whose block a crash left out
// of the run.
//
// The released keys go before the recount reads a list: the clear deletes
// every kindReleased record with the counts, and only then does the count
// phase count every stored list, a released one too, so after it each list
// holds its children and no record says otherwise. A sweep after the
// recount then gives a formerly released block's children their downs, as
// it does for any unmarked block.
func clearRun(ctx context.Context, store Store, run string) error {
	// Take the parked blocks out of the run while claimed. The recount gives
	// a block Dead before it a new ripe sequence, so a pop mark covers every
	// queued block until Adopt caps it once the recount is done.
	claimed := func(state *LivenessState) bool { return claimedBy(state, run) }
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		state, err := rec.GetState(ctx)
		if err != nil || !claimed(state) {
			return err
		}
		if _, popped, err := rec.popMark(ctx); err != nil || !popped {
			return err
		}
		return rec.raisePopMark(ctx, math.MaxUint64)
	})
	if err != nil {
		return err
	}

	// Take each page of parked blocks out of the run while Open, and delete
	// the page with it, ending at the first page the claim no longer owns.
	var refused bool
	for _, kind := range parkKinds {
		err := eachPage(ctx, store, kind, func(rec *Records, page *keyPage) (bool, error) {
			state, err := rec.GetState(ctx)
			if err != nil || !claimed(state) {
				refused = err == nil
				return true, err
			}
			if state.GetGeneration() == Generation_GENERATION_OPEN {
				if err := rec.unrunParked(ctx, kind, page); err != nil {
					return true, err
				}
			}
			return false, rec.clearPage(ctx, kind, page)
		})
		if err != nil || refused {
			return err
		}
	}

	// Clear the adoption's other records.
	return clearKinds(ctx, store, claimed, adoptionKinds...)
}

// clearKinds deletes every record of the kinds, a page of sliceRecords
// keys per transaction, as eachPage reads them, with the kind's empty key,
// a completion or mark record, after the last page. With keep set it stops,
// deleting nothing more, at the first transaction whose state keep
// refuses. Nothing writes the kinds while the adoption clears them, as
// clearRun and Adopt describe.
func clearKinds(ctx context.Context, store Store, keep func(*LivenessState) bool, kinds ...byte) error {
	// Clear each kind in pages while the adoption still owns the records.
	var refused bool
	for _, kind := range kinds {
		err := eachPage(ctx, store, kind, func(rec *Records, page *keyPage) (bool, error) {
			// End the clear at the first page the adoption no longer owns.
			if keep != nil {
				state, err := rec.GetState(ctx)
				if err != nil {
					return true, err
				}
				if !keep(state) {
					refused = true
					return true, nil
				}
			}
			return false, rec.clearPage(ctx, kind, page)
		})
		if err != nil || refused {
			return err
		}
	}
	return nil
}

// clearPage deletes the records of kind that page names, and the kind's
// empty key, a completion or mark record, once page is the kind's last.
func (r *Records) clearPage(ctx context.Context, kind byte, page *keyPage) error {
	err := page.each(func(key []byte) error {
		return r.tx.Delete(ctx, r.key(kind, key))
	})
	if err != nil || page.full {
		return err
	}
	return r.tx.Delete(ctx, r.key(kind))
}

// eachPage calls slice with each page of up to sliceRecords keys of kind,
// in key order, one write transaction per page, until slice reports stop
// or a page reaches the kind's end. A read snapshot fills each page from
// the last key the one before read, stepping over the deleted keys before
// it without holding the writer; slice decides each key from point reads.
// It yields to waiting writers between transactions.
//
// Cost: per page, one snapshot read of up to sliceRecords keys, and what
// slice reads and writes for them.
func eachPage(ctx context.Context, store Store, kind byte, slice func(rec *Records, page *keyPage) (bool, error)) error {
	var page keyPage
	var after []byte
	for {
		err := store.View(ctx, func(rec *Records) error {
			return rec.readKeys(ctx, &page, kind, after, sliceRecords, nil)
		})
		if err != nil {
			return err
		}
		var stop bool
		err = store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			var err error
			stop, err = slice(rec, &page)
			return err
		})
		if err != nil || stop || !page.full {
			return err
		}
		after = page.resume(after)
	}
}
