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

// AdoptPacer is implemented by a Store that paces adoption slices between
// transactions to bound background CPU and yield to foreground writers while
// preserving forward progress.
type AdoptPacer interface {
	// PaceAdopt waits after a committed slice for a pause based on its
	// duration. It returns ctx.Err() if the context ends while waiting.
	PaceAdopt(ctx context.Context, took time.Duration) error
}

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
	case adoptResumed:
		// The run continues from the Volume's adoption cursor.
	}

	// Count the holders, refuse a block stored without a child list, and
	// settle the stored blocks' counts, marking the Volume adopted.
	a := &adoption{store: store, run: run, res: &res, budget: upkeepBudget(store)}
	a.watch, _ = store.(AdoptWatcher)
	a.pacer, _ = store.(AdoptPacer)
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
	return clearKinds(ctx, store, adopted, nil, kindAdoptBorn, kindAdoptRoot)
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
		heads, err := rec.LogHeads(ctx, state)
		if err != nil {
			return err
		}
		state.UpCursor, state.DownCursor = heads.GetUpSeq(), heads.GetDownSeq()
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
// knew nothing of the switch also makes the next switch-on count again. It
// refuses to turn frees on with ErrListsDropped for a Volume that dropped its
// lists.
func SetFrees(ctx context.Context, store Store, frees bool) (*LivenessState, error) {
	var state *LivenessState
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Read the state. A switch already as asked writes nothing.
		var err error
		state, err = rec.GetState(ctx)
		if err != nil || state.GetFrees() == frees {
			return err
		}

		// Refuse frees on a Volume whose counts no list backs.
		if frees && state.GetListsDropped() {
			return ErrListsDropped
		}

		// Record the switch, and on switching on return to unadopted and clear
		// any Settled orphan-sweep completion marker so readoption rescans.
		state.Frees = frees
		if frees {
			state.Adoption = Adoption_ADOPTION_UNADOPTED
			state.AdoptionRun = ""
			state.AdoptCursor = nil
			state.Release = nil
			if err := rec.tx.Delete(ctx, rec.key(kindOrphansClear)); err != nil {
				return err
			}
			if err := rec.raiseAddRev(ctx); err != nil {
				return err
			}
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
		// Read the state.
		start, owner = adoptClaimed, run
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}

		// Refuse an adoption of a Volume that dropped its lists: its
		// counts would prove free a block whose parent has no list.
		if run != "" && state.GetListsDropped() {
			return ErrListsDropped
		}

		// Leave an adopted Volume.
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
		// holder, and the claim's clear deletes the release pages and the
		// queue of revive pages.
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
	// pacer paces adoption slices between transactions, or is nil.
	pacer AdoptPacer
	// strict refuses every holder of a block stored without a child list,
	// as AdoptStrictness describes.
	strict bool
	// slices counts the slices the run handled.
	slices uint64
	// listless holds the key of each block stored without a child list
	// whose holders the settle noted, read from the cursor's Listless by
	// refuseUnknown, so it covers the slices of every run of the settle.
	listless map[string]struct{}
	// listlessOver reports that the settle noted more listless blocks than
	// the cursor holds, so the garbage proof refuses.
	listlessOver bool
	// sampled holds the key of each listless block the result's sample
	// considered, so a slice the store runs again samples none twice.
	sampled map[string]struct{}
	// ancestry is the listless blocks' ancestry the garbage proof reads,
	// or nil until the settle's last slice asks for it.
	ancestry *ancestry
	// budget is how long each slice's own work holds the writer, as
	// UpkeepSlices describes, or zero for slices bounded by records alone.
	budget time.Duration
	// noted holds the listless blocks the running slice's transaction
	// noted, which pass merges into the result's sample once
	// the store commits that run: a store may run a transaction again, and
	// a timed run may end at another key than the run before it.
	noted []adoptRecord
	// markedSeen caches block keys already observed with a marked kindChildren
	// record (listMarked == true) during this Adopt run, bounded by
	// markedSeenMax. Invariant: a marked list is never downgraded to unmarked
	// or deleted while adopting, so skipping kindChildren re-reads for keys
	// in markedSeen preserves exact front semantics with zero stale state.
	markedSeen map[string]struct{}
}

// count runs the adoption's passes from the cursor: it counts every holder
// into the count records, then settles each stored block's count, marking
// the Volume adopted, or refuses when a holder references a block stored
// without a child list.
func (a *adoption) count(ctx context.Context) error {
	// Count each root at the block it held when the adoption began.
	roots, children := a.countRoots, a.countChildren
	if a.budget != 0 {
		roots, children = a.countRootsTimed, a.countChildrenTimed
	}
	err := a.pass(ctx, AdoptPhase_ADOPT_PHASE_ROOTS, roots, func(_ *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) error {
		cur.Phase = AdoptPhase_ADOPT_PHASE_CHILDREN
		return nil
	})
	if err != nil {
		return err
	}

	// Count the children of each block stored when the adoption began.
	err = a.pass(ctx, AdoptPhase_ADOPT_PHASE_CHILDREN, children, func(_ *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor) error {
		cur.Phase = AdoptPhase_ADOPT_PHASE_SETTLE
		cur.List, cur.Child = nil, nil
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
	err = a.settlePass(ctx)
	if !errors.Is(err, errNeedAncestry) {
		return err
	}

	// Find the ancestry of the listless blocks the settle noted outside the
	// writer, then run the last slice again, which proves their holders
	// unheld from it.
	if err := a.findAncestry(ctx); err != nil {
		return err
	}
	return a.settlePass(ctx)
}

// settlePass runs the settle pass from the cursor, as count describes.
func (a *adoption) settlePass(ctx context.Context) error {
	settle := a.settleLists
	if a.budget != 0 {
		settle = a.settleListsTimed
	}
	return a.pass(ctx, AdoptPhase_ADOPT_PHASE_SETTLE, settle, func(rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) error {
		// Refuse when a holder references a block stored without a
		// child list, unless the counts prove every such holder unheld.
		if err := a.refuseUnknown(ctx, rec, blocks, cur); err != nil {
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
		upSeq, err := rec.upHead(ctx, state)
		if err != nil {
			return err
		}
		if err := rec.capPopMark(ctx, upSeq); err != nil {
			return err
		}
		state.Adoption = Adoption_ADOPTION_ADOPTED
		state.AdoptCursor = nil
		return nil
	})
}

// adoptSlice handles the records of one pass after the cursor's key in one
// slice's transaction, adding what it counts to cur, and returns the key
// through which it handled every record and whether more may follow. A timed
// slice ends once clk is spent; one bounded by records ignores it.
type adoptSlice func(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor, clk sliceClock) ([]byte, bool, error)

// adoptEnd ends a pass in its last slice's transaction: it moves the cursor
// to the next phase, or refuses or finishes the adoption.
type adoptEnd func(rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor) error

// pass runs the slices of phase p from the cursor while the run holds the
// Volume, each transaction bounded by the run's slice budget, or by
// sliceRecords records per kind without one, yielding to waiting writers
// between them. Each slice's transaction moves the cursor past the key
// range it handled, in the state record it writes beside their counts. The
// cursor is a key range, never a record: a timed slice may end it on a key
// it found deleted, and Land's adoptCounted and the next slice's seek read
// it as the range at or before it. The children pass may also stop inside
// the next list, which countChildrenTimed records beside the range. The last slice calls end, which moves the
// cursor on, refuses or finishes, in the same transaction. A cursor past p
// skips the pass.
func (a *adoption) pass(ctx context.Context, p AdoptPhase, slice adoptSlice, end adoptEnd) error {
	// Keep the listless notes of the run of each transaction the store
	// commits, and of the last slice's run that end refused with
	// errNeedAncestry: that run read through the pass's end, the range the
	// slice reads again once the ancestry of its notes is found.
	var sliceMore bool
	var attemptBudget time.Duration
	update := func(ctx context.Context, fn func(*Records, block.StoreOps) error) error {
		// Run the slice transaction, keep committed notes, and pace before the next slice.
		attemptBudget = a.budget
		start := time.Now()
		err := updateUpkeep(ctx, a.store, fn)
		if err == nil || errors.Is(err, errNeedAncestry) {
			a.keepNoted()
		}
		if err == nil && sliceMore && a.pacer != nil {
			return a.pacer.PaceAdopt(ctx, time.Since(start))
		}
		return err
	}
	_, err := eachSlice(ctx, update, struct{}{}, nil, func(rec *Records, blocks block.StoreOps, _ struct{}) (struct{}, bool, error) {
		// Start the run's clock, and read the cursor while the run holds
		// the Volume.
		sliceMore = false
		clk := startClock(attemptBudget)

		// On a child slice retry, ask the clock for the smallest resumable
		// step. Replaying a cold batch of thousands of counts can exceed
		// the warm limit for taking the writer under sustained conflicts.
		// The next committed slice starts at the full budget again.
		if p == AdoptPhase_ADOPT_PHASE_CHILDREN && a.budget > 0 {
			attemptBudget = time.Nanosecond
		}
		a.noted = a.noted[:0]
		state, err := inRun(ctx, rec, a.run)
		if err != nil {
			return struct{}{}, false, err
		}
		cur := state.GetAdoptCursor()
		if cur.GetPhase() != p {
			return struct{}{}, false, nil
		}

		// Handle the slice, then move the cursor past it, or end the pass.
		last, more, err := slice(ctx, rec, blocks, state, cur, clk)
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
		sliceMore = more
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

// keepNoted adds each listless block the kept run of a slice noted that the
// run had not sampled to the result's sample. The cursor's Listless, not
// these notes, is what the garbage proof reads.
func (a *adoption) keepNoted() {
	if a.sampled == nil {
		a.sampled = make(map[string]struct{}, sampleSize)
	}
	for _, r := range a.noted {
		if len(a.res.UnknownSample) >= sampleSize {
			break
		}
		if _, ok := a.sampled[string(r.key)]; !ok {
			a.sampled[string(r.key)] = struct{}{}
			ref, _, _ := ParseBlockKey(r.key)
			a.res.UnknownSample = sample(a.res.UnknownSample, ref)
		}
	}
	a.noted = a.noted[:0]
}

// countChildren counts a holder of each child of the blocks of the next
// child lists, skipping a block born since the adoption began. It finishes
// the list a timed slice stopped inside, from the child after the cursor's,
// so a run that switched to record slices counts no holder twice.
func (a *adoption) countChildren(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor, _ sliceClock) ([]byte, bool, error) {
	return scanLists(ctx, rec, cur.GetAfter(), func(sl *listSlice) error {
		// Read the generation once for the slice.
		gen, err := rec.generation(ctx)
		if err != nil {
			return err
		}
		h := make(holds)
		for _, r := range sl.recs {
			if gen == Generation_GENERATION_OPEN && listMarked(r.value) {
				a.noteMarked(string(r.key))
			}
			w, err := walkList(r, &sl.born, gen, resumeChild(cur, r.key))
			if err != nil {
				return err
			}
			if _, _, err := w.add(h, -1); err != nil {
				return err
			}
		}
		if len(sl.recs) == 0 || bytes.Compare(sl.recs[len(sl.recs)-1].key, cur.GetList()) >= 0 {
			cur.List, cur.Child = nil, nil
		}
		return a.hold(ctx, rec, h)
	})
}

// countChildrenTimed is countChildren for a timed slice: it reads the next
// child lists and their birth marks in lockstep until clk is spent, as
// scanKinds describes, then counts the holders of their children in key
// order, accumulating up to holdBatch unique children across lists (checking
// clk every holdChunk children inside a large list and after every list)
// before flushing a hold, so the writer waits behind at most one batch's
// counts past the budget however long a list is. Stopped between lists, it
// returns the last list it counted. Stopped inside a list, it returns the
// list before it, or the cursor's key for the slice's first list, and records
// the list and its last counted child in cur's List and Child, from which the
// next slice resumes.
func (a *adoption) countChildrenTimed(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor, clk sliceClock) ([]byte, bool, error) {
	// Read the slice's lists and their birth marks.
	after := cur.GetAfter()
	scans, bound, err := rec.scanKinds(ctx, after, sliceRecords, clk, kindChildren, kindAdoptBorn)
	if err != nil {
		return nil, false, err
	}
	lists, born := scans[0], scans[1]

	// Count each list's children, accumulating holds across consecutive lists
	// up to holdBatch and checking clk every holdChunk children inside a large
	// list and after every list.
	gen, err := rec.generation(ctx)
	if err != nil {
		return nil, false, err
	}
	h := make(holds)
	for i, r := range lists {
		if gen == Generation_GENERATION_OPEN && listMarked(r.value) {
			a.noteMarked(string(r.key))
		}
		w, err := walkList(r, &born, gen, resumeChild(cur, r.key))
		if err != nil {
			return nil, false, err
		}
		beforePending := len(cur.GetList()) != 0 && bytes.Compare(r.key, cur.GetList()) < 0
		for {
			last, done, err := w.add(h, holdChunk)
			if err != nil {
				return nil, false, err
			}
			if done {
				break
			}
			// A refilled list before the saved cursor cannot stop midway.
			// Keep those exceptional batches small even after time expires.
			if len(h) >= holdBatch || (beforePending && len(h) >= 128) || (!beforePending && clk.spent()) {
				if err := a.hold(ctx, rec, h); err != nil {
					return nil, false, err
				}
				clear(h)

				// Stop inside the list once the clock is spent, unless an
				// earlier slice already recorded mid-list progress on a later
				// list (a concurrent hole refill landed between cur.After and
				// cur.List).
				if !beforePending && clk.spent() {
					cur.List, cur.Child = r.key, last
					return after, true, nil
				}
			}
		}
		if !beforePending {
			cur.List, cur.Child = nil, nil
		}
		after = r.key
		if len(h) >= holdBatch || (i+1 < len(lists) && clk.spent()) {
			if err := a.hold(ctx, rec, h); err != nil {
				return nil, false, err
			}
			clear(h)
			if i+1 < len(lists) && clk.spent() {
				return r.key, true, nil
			}
		}
	}
	if err := a.hold(ctx, rec, h); err != nil {
		return nil, false, err
	}
	if bound == nil || (len(cur.GetList()) != 0 && bytes.Compare(bound, cur.GetList()) >= 0) {
		cur.List, cur.Child = nil, nil
	}
	return bound, bound != nil, nil
}

// holdChunk is how many children of one large list a timed slice adds before
// re-checking its clock, and holdBatch is the number of unique children
// accumulated across lists or roots before flushing one batched hold. Together
// they keep mid-list clock checks cheap while letting s4db resolve keys in
// parallel.
const (
	holdChunk     = 16
	holdBatch     = 4096
	markedSeenMax = 65536
)

// resumeChild returns the last child of the list at key that the count has
// counted, from cur's List and Child, or nil to count the list from its first.
func resumeChild(cur *AdoptCursor, key []byte) []byte {
	if !bytes.Equal(key, cur.GetList()) {
		return nil
	}
	return cur.GetChild()
}

// listWalk walks the children of one child list record in key order, after
// the child a slice stopped at, for the count to add their holders.
type listWalk struct {
	// ref is the list's block, for errors.
	ref *block.BlockRef
	// packed is the encoded children not yet walked.
	packed []byte
	// returns is whether each walked child returns to the front.
	returns bool
}

// walkList returns the walk of the children of the list record r after the
// child from, or of all of them when from is nil, or an empty walk when the
// birth marks born of its range say Land gave birth to its block since the
// adoption began. While Open a list written from content returns each
// unverified child to the settle's front: the free proof may have popped the
// child while a short list left it Dead, and once this recount holds it
// again the walk must verify it before the flip, or the sweep deletes it.
func walkList(r adoptRecord, born *sortedRecords, gen Generation, from []byte) (*listWalk, error) {
	// Skip a block born since the adoption began.
	ref, isBorn, err := listed(r, born)
	if err != nil || isBorn {
		return &listWalk{}, err
	}
	w := &listWalk{
		ref:     ref,
		packed:  listKeys(r.value),
		returns: listMarked(r.value) && gen == Generation_GENERATION_OPEN,
	}

	// Skip the children counted already: the list is sorted, and the
	// child at from may be gone, since a Land may rewrite the list.
	for len(from) != 0 && len(w.packed) != 0 {
		key, err := w.peek()
		if err != nil {
			return nil, err
		}
		if bytes.Compare(key, from) > 0 {
			break
		}
		w.packed = w.packed[len(key):]
	}
	return w, nil
}

// peek returns the walk's next child without moving past it.
func (w *listWalk) peek() ([]byte, error) {
	key, ok := nextBlockKey(w.packed)
	if !ok {
		return nil, errors.Wrapf(errBadBlockKey, "child list of %s", w.ref.MarshalString())
	}
	return key, nil
}

// add adds a holder of each of the walk's next n children to h, or of all of
// them when n is negative, and returns the last child it added and whether
// the walk is done.
func (w *listWalk) add(h holds, n int) ([]byte, bool, error) {
	var last []byte
	for ; n != 0 && len(w.packed) != 0; n-- {
		key, err := w.peek()
		if err != nil {
			return nil, false, err
		}
		w.packed = w.packed[len(key):]
		h.add(key, w.returns)
		last = key
	}
	return last, len(w.packed) == 0, nil
}

// settleLists settles the blocks of the next child list and hole records,
// in key order. A hole has no list, but the count gave it the holders the
// lists reference it with, so its record is a tally too. Settled behind the
// cursor, the record reads right when a put refills the hole later. It reads
// each block's tally from the count records it scans beside them, and a count
// record with neither a list nor a hole is a holder of an unlisted block,
// which unlisted notes.
func (a *adoption) settleLists(ctx context.Context, rec *Records, blocks block.StoreOps, state *LivenessState, cur *AdoptCursor, _ sliceClock) ([]byte, bool, error) {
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

// settleListsTimed is settleLists for a timed slice: it reads the child
// list, hole, count and birth mark records in lockstep until clk is spent,
// as scanKinds describes, so the count records clearRun deleted are steps the
// clock counts, then settles them in key order, one block at a time, until
// clk is spent. It returns the last key it settled when the clock ends it
// before the scan's bound. A count record with neither a list nor a hole
// notes an unlisted block's holders at once, as unlisted describes.
func (a *adoption) settleListsTimed(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	state *LivenessState,
	cur *AdoptCursor,
	clk sliceClock,
) ([]byte, bool, error) {
	// Read the slice's records of each kind and the birth marks of its
	// range.
	scans, bound, err := rec.scanKinds(ctx, cur.GetAfter(), sliceRecords, clk, kindChildren, kindHole, kindCount, kindAdoptBorn)
	if err != nil {
		return nil, false, err
	}
	lists, holes, counts, born := scans[0], scans[1], scans[2], scans[3]

	// Settle the smallest list or hole with the tally of its count record,
	// or note a count record that sorts below both, which lacks either. A
	// block has a list or a hole record, never both, as settleLists states.
	for len(lists) != 0 || len(holes) != 0 || len(counts) != 0 {
		hole := len(holes) != 0 && (len(lists) == 0 || bytes.Compare(holes[0].key, lists[0].key) < 0)
		next := &lists
		if hole {
			next = &holes
		}
		var last []byte
		if len(counts) != 0 && (len(*next) == 0 || bytes.Compare(counts[0].key, (*next)[0].key) < 0) {
			last = counts[0].key
			if err := a.unlisted(ctx, blocks, cur, counts[:1]); err != nil {
				return nil, false, err
			}
			counts = counts[1:]
		} else {
			r := (*next)[0]
			*next = (*next)[1:]
			var tally []byte
			if len(counts) != 0 && bytes.Equal(counts[0].key, r.key) {
				tally, counts = counts[0].value, counts[1:]
			}
			if err := a.settle(ctx, rec, state, cur, r, hole, tally, &born); err != nil {
				return nil, false, err
			}
			last = r.key
		}
		if (len(lists) != 0 || len(holes) != 0 || len(counts) != 0) && clk.spent() {
			return last, true, nil
		}
	}
	return bound, bound != nil, nil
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

	// Note the holders of each stored block, and the block in the cursor for
	// the garbage proof beside them, and for the result's sample once the
	// store commits this run, as keepNoted does.
	for i, ok := range found {
		if !ok {
			continue
		}
		n, err := parseCount(lacking[i].value)
		if err != nil {
			return err
		}
		cur.Unknown += n
		noteListless(cur, lacking[i].key)
		a.noted = append(a.noted, lacking[i])
	}
	return nil
}

// noteListless notes the listless block at key in cur's Listless, kept in
// key order, or marks cur ListlessOver once Listless holds ancestryLimit.
//
// Invariant: the transaction that adds a block's holders to cur's Unknown
// notes the block here, so a committed cursor's Listless holds every block
// whose holders Unknown sums, unless ListlessOver is set. Listless never
// passes ancestryLimit, so the state record stays bounded however many
// listless blocks a Volume holds; past it the proof refuses.
func noteListless(cur *AdoptCursor, key []byte) {
	i, found := slices.BinarySearchFunc(cur.GetListless(), key, bytes.Compare)
	switch {
	case found:
	case len(cur.GetListless()) >= ancestryLimit:
		cur.ListlessOver = true
	default:
		cur.Listless = slices.Insert(cur.Listless, i, bytes.Clone(key))
	}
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
		if err := rec.deleteHoleNamers(ctx, r.key); err != nil {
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
	// end. Only such a block reads the head, so a slice that settles none
	// leaves a put that logs out of its read set.
	cur.Queued++
	ripe, err := rec.upHead(ctx, state)
	if err != nil {
		return err
	}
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
func (a *adoption) countRoots(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor, _ sliceClock) ([]byte, bool, error) {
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
			if start, err = rootHeld(value); err != nil {
				return nil, false, err
			}
		}
		if err := h.addRoot(cur, start); err != nil {
			return nil, false, err
		}
	}
	if err := a.hold(ctx, rec, h); err != nil {
		return nil, false, err
	}
	return names[len(names)-1], len(names) == sliceRecords, nil
}

// countRootsTimed is countRoots for a timed slice: it reads the root table
// and the moved roots' marks in lockstep until clk is spent, as scanKinds
// describes, so the deleted roots that root churn leaves are steps the clock
// counts, then counts each name in key order, batching up to holdBatch holds
// before flushing and checking clk after each name. It returns the last name
// it counted when the clock ends it before the scan's bound.
func (a *adoption) countRootsTimed(ctx context.Context, rec *Records, _ block.StoreOps, _ *LivenessState, cur *AdoptCursor, clk sliceClock) ([]byte, bool, error) {
	// Read the slice's roots and marks.
	scans, bound, err := rec.scanKinds(ctx, cur.GetAfter(), sliceRecords, clk, kindRoot, kindAdoptRoot)
	if err != nil {
		return nil, false, err
	}
	table, marks := scans[0], scans[1]

	// Count each name at its starting block: the mark's, or else the table's,
	// batching consecutive roots up to holdBatch before flushing one hold.
	h := make(holds)
	for len(table) != 0 || len(marks) != 0 {
		var name, start []byte
		if len(marks) != 0 && (len(table) == 0 || bytes.Compare(marks[0].key, table[0].key) <= 0) {
			name, start = marks[0].key, marks[0].value
		} else {
			name = table[0].key
			if start, err = rootHeld(table[0].value); err != nil {
				return nil, false, err
			}
		}
		if len(table) != 0 && bytes.Equal(table[0].key, name) {
			table = table[1:]
		}
		if len(marks) != 0 && bytes.Equal(marks[0].key, name) {
			marks = marks[1:]
		}
		if err := h.addRoot(cur, start); err != nil {
			return nil, false, err
		}
		more := len(table) != 0 || len(marks) != 0
		if len(h) >= holdBatch || (more && clk.spent()) {
			if err := a.hold(ctx, rec, h); err != nil {
				return nil, false, err
			}
			clear(h)
			if more && clk.spent() {
				return name, true, nil
			}
		}
	}
	if err := a.hold(ctx, rec, h); err != nil {
		return nil, false, err
	}
	return bound, bound != nil, nil
}

// rootHeld returns the block key the root table's entry value holds, empty
// for an attested root, which holds none.
func rootHeld(value []byte) ([]byte, error) {
	entry := &RootEntry{}
	if err := entry.UnmarshalVT(value); err != nil {
		return nil, err
	}
	return entry.GetHeld(), nil
}

// addRoot counts the holder a root that held the block key start at the
// adoption's start gives it, and the root in cur. A root that held none, as
// an attested root, holds nothing.
func (h holds) addRoot(cur *AdoptCursor, start []byte) error {
	// Count nothing for a root that held no block.
	if len(start) == 0 {
		return nil
	}
	if _, rest, err := ParseBlockKey(start); err != nil || len(rest) != 0 {
		return errBadBlockKey
	}
	cur.Roots++
	h.add(start, false)
	return nil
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
	// Accumulate holder count and whether any marked parent opened key.
	e := h[string(key)]
	e.n++
	e.open = e.open || open
	h[string(key)] = e
}

// noteMarked records key as having a marked kindChildren record within the
// bounded markedSeen cache.
func (a *adoption) noteMarked(key string) {
	if a.markedSeen == nil {
		a.markedSeen = make(map[string]struct{}, 1024)
	}
	if len(a.markedSeen) < markedSeenMax {
		a.markedSeen[key] = struct{}{}
	}
}

// hold adds the holders h counts to the count records. While Open a block a
// holder opens returns to the front unless its list is from content: the
// free proof may have popped it while it was Dead, and the walk must verify
// it before the flip. It reads the counts, and the lists of the opened
// blocks not already known marked, in a batch each in key order, so a slice
// costs batched reads rather than a random point read per holder. The settle
// finds a holder of a block stored without a child list.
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
			if _, marked := a.markedSeen[key]; !marked {
				opened = append(opened, key)
			}
		}
	}

	// Return each opened block with a list not from content to the front,
	// its list read in one batch, and remember marked blocks so repeated
	// references skip kindChildren reads.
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
		if !listed[i] {
			continue
		}
		if listMarked(lists[i]) {
			a.noteMarked(key)
			continue
		}
		if err := rec.addFront(ctx, []byte(key)); err != nil {
			return err
		}
	}
	return nil
}

// parkKinds and adoptionKinds are the kinds of record an adoption writes or
// replaces, which it clears before it counts the lists and after a failed
// run. parkKinds are the parked records, which clearRun takes out of the run
// as it deletes them. adoptionKinds are the rest: the counts, free queue, the
// up and down logs, its marks, release pages, the record that a recount is
// due, and the counts the settle froze at the flip. Revive pages clearRun
// takes apart, as clearRevivePages describes.
var (
	parkKinds     = []byte{kindParked, kindReleased}
	adoptionKinds = []byte{
		kindCount, kindQueue, kindUpLog, kindDownLog,
		kindAdoptBorn, kindAdoptRoot, kindReleasePage, kindRewritten, kindUnmarkedCount,
		kindOrphansClear,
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
	// Raise the pop mark while claimed. The recount gives a block Dead before
	// it a new ripe sequence, so a pop mark covers every queued block until
	// Adopt caps it once the recount is done.
	claimed := func(state *LivenessState) bool { return claimedBy(state, run) }
	var reviving bool
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Learn whether a paged revive left a queue. Only the netting of an
		// adopted Volume starts one, so none starts while the run holds the
		// claim.
		state, err := rec.GetState(ctx)
		if err != nil || !claimed(state) {
			return err
		}
		reviving = state.Reviving()

		// Raise the mark.
		if _, popped, err := rec.popMark(ctx); err != nil || !popped {
			return err
		}
		return rec.raisePopMark(ctx, math.MaxUint64)
	})
	if err != nil {
		return err
	}

	// Report clearing progress through AdoptWatcher so large clearRun passes
	// log periodically rather than going silent while draining parked records.
	watch, _ := store.(AdoptWatcher)
	var clearSlices uint64
	onSlice := func() {
		clearSlices++
		if watch != nil {
			watch.AdoptProgress(AdoptProgress{Clearing: true, Slices: clearSlices})
		}
	}

	// Take each page of parked blocks out of the run while Open, and delete
	// the page with it, ending at the first page the claim no longer owns.
	var refused bool
	for _, kind := range parkKinds {
		err := eachPage(ctx, store, kind, sliceRecords, onSlice, func(rec *Records, page *keyPage) (bool, error) {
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

	// Return the children of each revive page to the front while Open, as
	// for a released park, and delete the page with it.
	if reviving {
		if err := clearRevivePages(ctx, store, claimed); err != nil {
			return err
		}
	}

	// Clear the adoption's other records.
	return clearKinds(ctx, store, claimed, onSlice, adoptionKinds...)
}

// clearRevivePages empties the queue of revive pages a paged revive left,
// one page per transaction, while keep accepts the state. While Open it
// first returns each page's children to the front, as unrunParked does for a
// released park: the recount gives them their holders, but the walk may have
// popped one while the released park left it unheld. The claim leaves the
// queue in the state for this clear, so no page outlives its bound.
func clearRevivePages(ctx context.Context, store Store, keep func(*LivenessState) bool) error {
	for {
		var done bool
		err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			// Read the head page while the adoption still owns the records.
			state, err := rec.GetState(ctx)
			if err != nil || !keep(state) || !state.Reviving() {
				done = true
				return err
			}
			children, _, err := rec.tx.Get(ctx, rec.revivePageKey(state.GetReviveNext()))
			if err != nil {
				return err
			}

			// Return its children to the front, and take it off the queue. A
			// missing page has none to return.
			if state.GetGeneration() == Generation_GENERATION_OPEN {
				if err := rec.pushChildren(ctx, children, nil); err != nil {
					return err
				}
			}
			if err := rec.setRevivePage(ctx, state, nil); err != nil {
				return err
			}
			return rec.SetState(ctx, state)
		})
		if err != nil || done {
			return err
		}
	}
}

// clearSliceRecords bounds the pure-delete pages clearKinds commits in one
// transaction: deleting 1024 small keys reads only the state record and writes
// ~50 KiB of tombstones (well inside a single 1 MiB s4db chunk even for long
// root names), cutting clear commits 4x on large Volumes while keeping each
// commit under a couple of milliseconds.
const clearSliceRecords = 1024

// clearKinds deletes every record of the kinds, a page of clearSliceRecords
// keys per transaction, as eachPage reads them, with the kind's empty key,
// a completion or mark record, after the last page. With keep set it stops,
// deleting nothing more, at the first transaction whose state keep
// refuses. Nothing writes the kinds while the adoption clears them, as
// clearRun and Adopt describe.
func clearKinds(ctx context.Context, store Store, keep func(*LivenessState) bool, onSlice func(), kinds ...byte) error {
	// Clear each kind in pages while the adoption still owns the records.
	var refused bool
	for _, kind := range kinds {
		err := eachPage(ctx, store, kind, clearSliceRecords, onSlice, func(rec *Records, page *keyPage) (bool, error) {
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

// eachPage calls slice with each page of up to limit keys of kind,
// in key order, one write transaction per page, until slice reports stop
// or a page reaches the kind's end. updateUpkeep runs each page's
// transaction, so slice's reads and the commit's lookups of the keys it
// deletes run before the store's writer, which only the commit holds. A read
// snapshot fills each page from the last key the one before read, stepping
// over the deleted keys before it without holding the writer; slice decides
// each key from point reads. When onSlice is non-nil it runs after each
// committed page. It yields to waiting writers between transactions.
//
// Cost: per page, one snapshot read of up to limit keys, and what slice reads
// and writes for them.
func eachPage(ctx context.Context, store Store, kind byte, limit int, onSlice func(), slice func(rec *Records, page *keyPage) (bool, error)) error {
	var page keyPage
	var after []byte
	for {
		err := store.View(ctx, func(rec *Records) error {
			return rec.readKeys(ctx, &page, kind, after, limit, nil)
		})
		if err != nil {
			return err
		}
		var stop bool
		err = updateUpkeep(ctx, store, func(rec *Records, _ block.StoreOps) error {
			var err error
			stop, err = slice(rec, &page)
			return err
		})
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
		if onSlice != nil && len(page.ends) != 0 {
			onSlice()
		}
		if !page.full {
			return nil
		}
		after = page.resume(after)
	}
}
