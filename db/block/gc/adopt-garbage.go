package block_gc

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// garbageBudget bounds the records one garbage proof reads in the settle's
// last transaction: the up log's keys since the ancestry scan, four records
// of each ancestry block, a queue entry of each at zero, and whether each
// listless block is stored. A proof that needs more keeps the refusal, so the
// transaction holds the writer about as long as a few settle slices.
const garbageBudget = 16 * sliceRecords

// ancestryLimit bounds the blocks of one ancestry, the listless blocks the
// settle noted included, so the proof's five reads of each fit its budget.
const ancestryLimit = garbageBudget / 8

// ancestryScanBudget bounds the child lists and up log keys the ancestry
// scan reads across all its passes. Past it the ancestry may be incomplete,
// and the adoption refuses.
const ancestryScanBudget = 1 << 22

// errNeedAncestry aborts the settle's last transaction when the garbage proof
// needs the ancestry of the listless blocks, so count finds it outside the
// writer and runs the last slice again.
var errNeedAncestry = errors.New("the garbage proof needs the listless blocks' ancestry")

// ancestry is the blocks whose child lists may hold, directly or through each
// other, the listless blocks the settle noted, found in read snapshots before
// the proof. It only limits what the proof reads: the proof checks every
// record it relies on in its own transaction, so an ancestry that misses a
// block or holds an extra one can only keep a refusal.
type ancestry struct {
	// members holds the key of each listless block and each block whose list
	// names a member.
	members map[string]struct{}
	// parents holds, by member key, the keys of the members whose lists name
	// it.
	parents map[string]map[string]struct{}
	// upped holds each member Land logged an up for, from the up cursor to
	// upFrom.
	upped map[string]struct{}
	// upFrom is the up log sequence the proof reads on from.
	upFrom uint64
	// exceeded reports an ancestry past ancestryLimit, or a scan past
	// ancestryScanBudget, so the proof refuses.
	exceeded bool
}

// findAncestry finds the ancestry of the listless blocks the settle noted.
// The count records hold no reverse edges, so it reads every child list,
// sliceRecords per read snapshot, adding the owner of each list that names a
// member, and repeats until a pass adds none: one pass per level the key
// order hides, and at least two. It then reads the up log since the up cursor
// in one snapshot, noting the members given an up. It holds no writer, and
// marks the ancestry exceeded past ancestryLimit members or
// ancestryScanBudget reads.
func (a *adoption) findAncestry(ctx context.Context) error {
	// Seed the ancestry with the listless blocks.
	anc := &ancestry{
		members:  make(map[string]struct{}, len(a.listless)),
		parents:  make(map[string]map[string]struct{}),
		upped:    make(map[string]struct{}),
		exceeded: a.listlessOver,
	}
	maps.Copy(anc.members, a.listless)
	a.ancestry = anc

	// Scan the lists until a pass adds no member.
	var reads int
	for grew := true; grew && !anc.exceeded; {
		var err error
		if grew, err = anc.scanPass(ctx, a.store, &reads); err != nil {
			return err
		}
	}
	if anc.exceeded {
		return nil
	}

	// Note the members given an up since the up cursor.
	return a.store.View(ctx, func(rec *Records) error {
		return anc.readUps(ctx, rec, reads)
	})
}

// scanPass reads every child list once, in snapshots of sliceRecords lists,
// adding the owner of each list that names a member, and reports whether it
// added one. reads counts the lists read across passes.
func (anc *ancestry) scanPass(ctx context.Context, store Store, reads *int) (bool, error) {
	var grew bool
	var after []byte
	for {
		// Read the next slice of lists in a snapshot.
		var recs []adoptRecord
		err := store.View(ctx, func(rec *Records) error {
			var err error
			recs, err = rec.scanAfter(ctx, kindChildren, after, sliceRecords)
			return err
		})
		if err != nil {
			return false, err
		}

		// Note the owner of each list naming a member.
		for _, r := range recs {
			added, err := anc.note(r)
			if err != nil {
				return false, err
			}
			grew = grew || added
		}

		// Stop past the bounds or at the last list.
		*reads += len(recs)
		if *reads > ancestryScanBudget || len(anc.members) > ancestryLimit {
			anc.exceeded = true
			return false, nil
		}
		if len(recs) < sliceRecords {
			return grew, nil
		}
		after = recs[len(recs)-1].key
	}
}

// note adds the owner of the list r to the members when the list names one,
// with an edge from each member it names, and reports whether the owner is
// new.
func (anc *ancestry) note(r adoptRecord) (bool, error) {
	// Note an edge from each member the list names.
	owner := string(r.key)
	var names bool
	err := eachKey(listKeys(r.value), func(key []byte) error {
		// Skip a child outside the ancestry.
		if _, ok := anc.members[string(key)]; !ok {
			return nil
		}

		// Note the owner among the child's parents.
		if anc.parents[string(key)] == nil {
			anc.parents[string(key)] = make(map[string]struct{})
		}
		anc.parents[string(key)][owner] = struct{}{}
		names = true
		return nil
	})
	if err != nil || !names {
		return false, err
	}

	// Add the owner.
	if _, ok := anc.members[owner]; ok {
		return false, nil
	}
	anc.members[owner] = struct{}{}
	return true, nil
}

// readUps notes the members Land logged an up for from the up cursor to the
// up log's end, and the sequence the proof reads on from. reads is what the
// scan read before, and the ancestry is exceeded past ancestryScanBudget.
func (anc *ancestry) readUps(ctx context.Context, rec *Records, reads int) error {
	// Start at the up cursor, in a snapshot the store may run again.
	state, err := rec.GetState(ctx)
	if err != nil {
		return err
	}
	anc.upFrom = state.GetUpCursor()
	clear(anc.upped)

	// Note each upped member, stopping past the bound.
	return rec.scanUps(ctx, anc.upFrom, func(seq uint64, keys []byte) (bool, error) {
		anc.upFrom = seq + 1
		err := eachKey(keys, func(key []byte) error {
			reads++
			if _, ok := anc.members[string(key)]; ok {
				anc.upped[string(key)] = struct{}{}
			}
			return nil
		})
		anc.exceeded = reads > ancestryScanBudget
		return !anc.exceeded, err
	})
}

// refuseUnknown refuses the adoption with ErrAdoptUnknown when the settle
// noted a holder of a block stored without a child list that the counts do
// not prove unheld, as AdoptStrictness describes, naming the first such
// holder it finds, and otherwise notes in the result how many holders it
// ignored. It runs in the settle's last transaction, after every count record
// settled, and returns errNeedAncestry when it needs the ancestry first. The
// proof reads the listless blocks from cur, which records those every run of
// the settle noted, so a run that resumed the settle proves them too. A
// refusal ends the adoption with this run's counts, so it first keeps the
// run's notes, and the result's sample names the blocks this run noted.
func (a *adoption) refuseUnknown(ctx context.Context, rec *Records, blocks block.StoreOps, cur *AdoptCursor) error {
	// Pass a Volume without such a holder, and refuse every one when strict.
	unknown := cur.GetUnknown()
	a.res.Ignored = 0
	if unknown == 0 {
		return nil
	}
	if a.strict {
		a.keepNoted()
		return errors.Wrapf(ErrAdoptUnknown, "%d holders, strict, sample %v", unknown, a.res.UnknownSample)
	}

	// A Volume with zero named roots, zero root moves, zero born blocks, and
	// zero unnetted ups holds nothing, so every listless holder is unheld in O(1).
	if unheld, err := allUnheldWithNoRoots(ctx, rec); err != nil {
		return err
	} else if unheld {
		a.res.Ignored = unknown
		return nil
	}

	// Take the listless blocks every run of the settle noted from the
	// cursor, then find their ancestry outside the writer first.
	a.takeListless(cur)
	if a.ancestry == nil {
		return errNeedAncestry
	}

	// Prove the holders unheld, and refuse unless the proof covers each.
	ignored, why, err := a.garbageHolds(ctx, rec, blocks)
	if err != nil {
		return err
	}
	a.res.Ignored = ignored
	if why == "" && ignored != unknown {
		why = "the adopt cursor lacks some listless blocks the settle noted"
	}
	if why != "" {
		a.keepNoted()
		return errors.Wrapf(ErrAdoptUnknown, "%d holders, %d proven unheld: %s, sample %v", unknown, ignored, why, a.res.UnknownSample)
	}
	return nil
}

// takeListless sets the listless blocks the garbage proof reads to those
// cur's Listless records, and the proof to refuse when cur is ListlessOver or
// records more than ancestryLimit, as only a damaged cursor does.
//
// Invariant: the set may lack a block the settle noted, as a cursor an older
// build wrote does, but then the proof's ignored holders fall short of
// Unknown and the adoption refuses. A noted block is never dropped while the
// cursor claims to hold every one, since noteListless writes it in the
// transaction that adds its holders.
func (a *adoption) takeListless(cur *AdoptCursor) {
	// Refuse a cursor past its bound.
	keys := cur.GetListless()
	a.listlessOver = cur.GetListlessOver() || len(keys) > ancestryLimit
	a.listless = make(map[string]struct{}, min(len(keys), ancestryLimit))
	if a.listlessOver {
		return
	}

	// Read each block the cursor records.
	for _, key := range keys {
		a.listless[string(key)] = struct{}{}
	}
}

// allUnheldWithNoRoots reports whether the Volume holds zero named roots, zero
// lease roots, zero adoption root moves, zero adoption births, zero unnetted
// ups, zero revive pages, and is not Sweeping, in which case every stored
// block is unheld garbage and needs no ancestry walk.
func allUnheldWithNoRoots(ctx context.Context, rec *Records) (bool, error) {
	// Reject a Sweeping generation or pending ups/revive pages.
	state, err := rec.GetState(ctx)
	if err != nil {
		return false, err
	}
	if state.GetGeneration() == Generation_GENERATION_SWEEPING || state.GetReviveNext() != state.GetReviveEnd() {
		return false, nil
	}
	heads, err := rec.LogHeads(ctx, state)
	if err != nil {
		return false, err
	}
	if heads.GetUpSeq() != state.GetUpCursor() {
		return false, nil
	}

	// Confirm every root, lease-root, adoption-root, and adoption-birth prefix is empty.
	for _, kind := range []byte{kindRoot, kindLeaseRoot, kindAdoptRoot, kindAdoptBorn} {
		has, err := rec.anyKey(ctx, rec.key(kind))
		if err != nil || has {
			return false, err
		}
	}
	return true, nil
}

// Invariant: adopt ignores a hold only from a block proven unheld by roots,
// leases and listed parents; it never consults walk reach.
//
// garbageHolds returns the holders of the listless blocks the settle noted
// that the adoption's own counts prove unheld, reading only their ancestry,
// and why it proves fewer than all, or "" when it proves each. A listed block
// is unheld when the settle left it at zero, so no root in any bucket, leased
// or not, and no listed parent holds it, and Land logged no up for it since
// the mark: the queue holds it. A listed block is also unheld once the lists
// of unheld blocks give it as many downs as its settled count, so the proof
// releases the lists of the ancestry's unheld blocks through such chains, in
// rounds, as the collector's frees would, and writes nothing. The graph is
// content-addressed, so a chain ends. A listless block keeps its count as a
// plain tally, and its holders are proven unheld when its downs equal that
// tally, compared per block.
//
// Any doubt keeps every holder: an exceeded ancestry; a Sweeping generation,
// whose counts two kinds of record hold; more downs than a count holds; or a
// proof past garbageBudget. A block born or given an up since the mark, whose
// holders the logs hold, is never unheld. The downs Land logged since the
// mark are left out, which only keeps holders.
func (a *adoption) garbageHolds(ctx context.Context, rec *Records, blocks block.StoreOps) (uint64, string, error) {
	// Doubt an exceeded ancestry, and the counts while Sweeping.
	if a.ancestry.exceeded {
		return 0, "the listless blocks' ancestry passed its bound", nil
	}
	gen, err := rec.generation(ctx)
	if err != nil || gen == Generation_GENERATION_SWEEPING {
		return 0, "the counts are sweeping", err
	}

	// Read the ancestry's records and the ups logged since the scan.
	p := &garbageProof{
		rec:    rec,
		anc:    a.ancestry,
		budget: garbageBudget,
		upped:  maps.Clone(a.ancestry.upped),
		info:   make(map[string]garbageBlock, len(a.ancestry.members)),
		downs:  make(map[string]uint64),
		pushed: make(map[string]struct{}),
	}
	if err := p.read(ctx); err != nil || p.doubt != "" {
		return 0, p.doubt, err
	}

	// Release the seeds' lists, and each round's unheld blocks' lists after.
	frontier, err := p.seeds(ctx)
	for err == nil && p.doubt == "" && len(frontier) != 0 {
		frontier, err = p.round(frontier)
	}
	if err != nil || p.doubt != "" {
		return 0, p.doubt, err
	}
	return p.listlessHolds(ctx, blocks, a.listless)
}

// garbageProof is the state of one garbageHolds proof.
type garbageProof struct {
	// rec reads the records of the settle's last transaction.
	rec *Records
	// anc is the ancestry the proof reads.
	anc *ancestry
	// budget is the records the proof may still read.
	budget int
	// upped holds the key of each member Land logged an up for since the
	// mark.
	upped map[string]struct{}
	// info holds the records the proof read of each member, by key.
	info map[string]garbageBlock
	// downs counts the holders the unheld blocks' lists give each member, by
	// key, one per list entry.
	downs map[string]uint64
	// pushed holds the key of each listed member the proof found unheld.
	pushed map[string]struct{}
	// doubt is why the proof keeps every holder, or "".
	doubt string
}

// garbageBlock is the records a garbage proof read of one block.
type garbageBlock struct {
	// state is what the block's records say of its holders.
	state garbageState
	// count is the count record's value, valid when counted.
	count []byte
	// counted reports a count record.
	counted bool
	// list is the child list record's value, valid when listed.
	list []byte
}

// garbageState is what a block's records say of its holders to a garbage
// proof.
type garbageState int

// The zero state is garbageLogged, so a block the proof never read counts as
// held.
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

// spend takes n reads from the budget, noting the doubt and taking none when
// the budget lacks them.
func (p *garbageProof) spend(n int) bool {
	if n > p.budget {
		p.doubt = "the proof passed its read budget"
		return false
	}
	p.budget -= n
	return true
}

// read reads the ups logged since the ancestry scan, then the count, list,
// birth and hole records of every member, four batches of reads.
func (p *garbageProof) read(ctx context.Context) error {
	// Read the ups since the scan, keeping the members'.
	err := p.rec.scanUps(ctx, p.anc.upFrom, func(_ uint64, keys []byte) (bool, error) {
		var n int
		err := eachKey(keys, func(key []byte) error {
			n++
			if _, ok := p.anc.members[string(key)]; ok {
				p.upped[string(key)] = struct{}{}
			}
			return nil
		})
		return p.spend(n), err
	})
	if err != nil || p.doubt != "" || !p.spend(4*len(p.anc.members)) {
		return err
	}

	// Read each kind in one batch.
	keys := slices.Sorted(maps.Keys(p.anc.members))
	var values [4][][]byte
	var found [4][]bool
	for i, kind := range []byte{kindCount, kindChildren, kindAdoptBorn, kindHole} {
		reads := make([][]byte, len(keys))
		for j, key := range keys {
			reads[j] = p.rec.key(kind, []byte(key))
		}
		if values[i], found[i], err = kvtx.GetBatch(ctx, p.rec.tx, reads); err != nil {
			return err
		}
	}

	// Note each member's records and the state they give it.
	for j, key := range keys {
		state := garbageListless
		_, up := p.upped[key]
		switch {
		case found[2][j] || up:
			state = garbageLogged
		case found[1][j]:
			state = garbageListed
		case found[3][j]:
			state = garbageHole
		}
		p.info[key] = garbageBlock{state: state, count: values[0][j], counted: found[0][j], list: values[1][j]}
	}
	return nil
}

// seeds returns the listed members the settle left at zero that the queue
// holds, each pushed once: the blocks no root and no listed parent holds.
func (p *garbageProof) seeds(ctx context.Context) ([][]byte, error) {
	// Gather the listed members at zero, with the queue key of each.
	var zero [][]byte
	var reads [][]byte
	for _, key := range slices.Sorted(maps.Keys(p.info)) {
		b := p.info[key]
		if b.state != garbageListed || !b.counted {
			continue
		}
		holders, ripe, err := decodeHolders(b.count)
		if err != nil {
			return nil, err
		}
		if holders == 0 {
			zero, reads = append(zero, []byte(key)), append(reads, p.rec.queueKey(ripe, []byte(key)))
		}
	}

	// Seed with the ones on the queue.
	if len(zero) == 0 || !p.spend(len(zero)) {
		return nil, nil
	}
	_, queued, err := kvtx.GetBatch(ctx, p.rec.tx, reads)
	if err != nil {
		return nil, err
	}
	var out [][]byte
	for i, key := range zero {
		if queued[i] {
			p.pushed[string(key)] = struct{}{}
			out = append(out, key)
		}
	}
	return out, nil
}

// round releases the child lists of frontier, giving each member they name a
// down per entry, and returns the listed members it leaves unheld, or notes
// the doubt of a count the downs exceed.
func (p *garbageProof) round(frontier [][]byte) ([][]byte, error) {
	// Give each member each list names its down. The proof read each list in
	// the same transaction.
	touched := make(map[string]struct{})
	for _, parent := range frontier {
		err := eachKey(listKeys(p.info[string(parent)].list), func(key []byte) error {
			if _, ok := p.anc.members[string(key)]; ok {
				p.downs[string(key)]++
				touched[string(key)] = struct{}{}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	// Take each listed member whose downs reach its count.
	var out [][]byte
	for _, key := range slices.Sorted(maps.Keys(touched)) {
		unheld, err := p.unheld(key)
		if err != nil || p.doubt != "" {
			return nil, err
		}
		if unheld {
			p.pushed[key] = struct{}{}
			out = append(out, []byte(key))
		}
	}
	return out, nil
}

// unheld reports whether the listed member at key, not pushed yet, has as
// many downs as its settled count, noting the doubt when it has more.
func (p *garbageProof) unheld(key string) (bool, error) {
	// Read the settled count: one holder without a record.
	b := p.info[key]
	if b.state != garbageListed {
		return false, nil
	}
	holders := uint64(1)
	if b.counted {
		var err error
		if holders, _, err = decodeHolders(b.count); err != nil {
			return false, err
		}
	}

	// Compare it with the downs.
	downs := p.downs[key]
	if downs > holders {
		p.doubt = "block " + keyName(key) + " has more downs than holders"
		return false, nil
	}
	_, done := p.pushed[key]
	return downs == holders && !done, nil
}

// listlessHolds returns the plain tallies of the listless blocks whose downs
// equal them, each still stored without a child list, and why it left any
// out, naming the first such block and the holder the proof left held. A block
// born or given an up since the mark, listed, a hole, or no longer stored
// counts nothing.
func (p *garbageProof) listlessHolds(ctx context.Context, blocks block.StoreOps, listless map[string]struct{}) (uint64, string, error) {
	// Read whether each listless block is still stored.
	keys := slices.Sorted(maps.Keys(listless))
	refs := make([]*block.BlockRef, len(keys))
	for i, key := range keys {
		ref, rest, err := ParseBlockKey([]byte(key))
		if err != nil || len(rest) != 0 {
			return 0, "", errBadBlockKey
		}
		refs[i] = ref
	}
	if !p.spend(len(refs)) {
		return 0, p.doubt, nil
	}
	stored, err := blocks.GetBlockExistsBatch(ctx, refs)
	if err != nil {
		return 0, "", err
	}

	// Sum the tallies the downs cover, noting the first block left out.
	var ignored uint64
	var why string
	for i, key := range keys {
		n, uncovered, err := p.listlessHold(key, stored[i])
		if err != nil {
			return 0, "", err
		}
		ignored += n
		if why == "" {
			why = uncovered
		}
	}
	return ignored, why, nil
}

// listlessHold returns the plain tally of the listless block at key when the
// proof's downs equal it, or why the proof left its holders held.
func (p *garbageProof) listlessHold(key string, stored bool) (uint64, string, error) {
	// Take only a stored block still without a list or a log entry.
	name := "block " + keyName(key)
	b := p.info[key]
	if b.state != garbageListless || !b.counted || !stored {
		return 0, name + " changed since the settle noted it", nil
	}
	n, err := parseCount(b.count)
	if err != nil {
		return 0, "", err
	}

	// Compare its downs with its tally, naming a holder left held.
	switch downs := p.downs[key]; {
	case downs > n:
		return 0, name + " has more downs than holders", nil
	case downs < n:
		return 0, name + " is held by " + p.heldParent(key), nil
	}
	return n, "", nil
}

// heldParent names the first member whose list names the block at key that
// the proof did not prove unheld, or the holders the ancestry does not hold.
func (p *garbageProof) heldParent(key string) string {
	for _, parent := range slices.Sorted(maps.Keys(p.anc.parents[key])) {
		if _, ok := p.pushed[parent]; !ok {
			return "block " + keyName(parent) + ", which the counts do not prove unheld"
		}
	}
	return "a root or a holder outside the scanned lists"
}

// keyName returns the block reference the block key names, or the key in hex
// when it names none.
func keyName(key string) string {
	ref, rest, err := ParseBlockKey([]byte(key))
	if err != nil || len(rest) != 0 {
		return fmt.Sprintf("%x", key)
	}
	return ref.MarshalString()
}
