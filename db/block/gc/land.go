package block_gc

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// BucketRoots are the root moves of one bucket a Land makes.
type BucketRoots struct {
	// BucketID is the bucket.
	BucketID string
	// Roots are the moves.
	Roots []block.NamedRoot
	// Mode is what Land does when a move that requires its blocks held finds
	// a block that is not, as requireTree describes.
	Mode HeldMode
	// StageHeld reports whether an open stage holds ref, read in the Land's
	// transaction, for the moves that require their blocks held. Nil reports
	// that none does.
	StageHeld func(ctx context.Context, ref *block.BlockRef) (bool, error)
	// AttestSettled reports whether a root the writer marked attested may
	// land attested on a block the store lacks, read in the Land's
	// transaction before the Land writes anything, so no write commits
	// between the read and the root. Land reads it only for a move with an
	// attested root. Nil refuses such a root as a root onto a missing block.
	AttestSettled func(ctx context.Context) (bool, error)
	// Observed receives, in HeldObserve, the count of blocks not held by
	// reason when any is nonzero, or no counts and the error when the check
	// failed or was cancelled, before the Land's transaction commits, so it
	// also counts a Land that later fails. Nil drops them.
	Observed func(notHeld [NotHeldPut + 1]uint64, err error)
}

// HeldMode is what Land does with a move that requires its blocks held when
// a block it reaches is not.
type HeldMode uint8

const (
	// HeldEnforce refuses the Land with block.ErrRootNotHeld.
	HeldEnforce HeldMode = iota
	// HeldObserve lands the move and reports the blocks to Observed.
	HeldObserve
	// HeldOff checks nothing.
	HeldOff
)

// NotHeldReason says which block of a move that requires its blocks held is
// not held.
type NotHeldReason uint8

const (
	// NotHeldRoot is the block the root moves onto, which the batch does not
	// store, or stores only through a copied entry: a repeat that stores the
	// tree again in its batch, from content, lands.
	NotHeldRoot NotHeldReason = iota
	// NotHeldChild is a child outside the batch of a block the batch stores:
	// one the writer stored in an earlier batch, or never did, or one the
	// batch stores only through a copied entry. Land cannot tell which, so a
	// repeat lands only if it stores the child again, from content.
	NotHeldChild
	// NotHeldPut is a block the batch gives birth to and gives no holder:
	// no root moves onto it, no block the batch stores references it, and
	// its count records no holder from before.
	NotHeldPut
)

// Land stores entries and moves the roots of each bucket in moves in one
// write transaction, with the liveness records in rec and the block bytes in
// blocks, appending the holders it adds to the up log and the ones it
// removes to the down log, in pages of logPageKeys keys. It returns, for
// each entry, whether blocks held its bytes before. It is the one write path
// that changes holders.
//
// A block is stored, in the liveness sense, while its child list exists. An
// entry whose block has no child list is born: Land writes its list. A born
// block has one holder implied by its record, which is the first holder this
// transaction gives it: a born parent in the batch that references it, or a
// root that moves onto it. Every further holder is an up: a child of a born
// block that the batch does not store, a root moving onto a block stored
// before, and the second and later holders of a born block. Every root moving
// off a block is a down, and so is the implied holder of a born block no holder
// in the batch references: such a put is garbage once its down ages past the
// grace period, unless a later Land holds the block first, which a writer must
// do within the grace period.
//
// A put of a stored block, one whose list exists, holds it as a born put
// does: an up now and a down for that implied holder, so the block lives at
// least one grace period past the put, and a writer that puts a tree across
// several batches keeps each block it puts again.
//
// Land dequeues each stored block it holds: a root moving onto it, a born
// block or a refilled hole naming it, or a put of it again. It reads their
// count records in the batch that reads the puts' counts and deletes the
// queue entry of each at zero, so the free cannot take a block whose up has
// not netted yet. It dequeues only a block it also gives an up, which nets
// later and lifts the count off zero.
//
// A root's Previous must match the block the name holds, or Land writes nothing
// and returns block.ErrRootMoved. A root must reference a block the store holds
// or the batch stores, unless the writer marked it attested
// (block.NamedRoot.Attested): onto a block the store lacks, such a root is
// recorded attested, holds nothing, and every reader of holders, marks and
// fronts reads it as a free name, so it frees and walks nothing on its own
// account. Moving a name off an attested block appends no down. A root that
// references a lease and a block moves only while the lease is live at now, or
// Land writes nothing and returns ErrLeaseLapsed, so no root joins a lease the
// collector may be releasing.
//
// A tombstone evicts a block's bytes and its proof but keeps its child list
// and count, so a cache that evicts a live block leaves a hole the collector
// steps over, and only the collector frees.
//
// A block's place in the graph is its child list record, not its bytes. A put
// that finds the list without the bytes, such as a block a cache evicted,
// counts the block as already stored: it stores the bytes and holds it as
// above. A block the store lost together with its list is a hole whose parents'
// lists still reference it and whose children's counts still include it. The
// audit records each hole it finds under a live root and restores its count
// from the holders it found, and a put of a recorded hole counts it as stored
// too: Land writes its list back, and its children gain no holder. A put of an
// unrecorded hole counts it as a new block the batch gives no holder, so it
// keeps the block only through an invariant the adoption sets: a block without
// a child list counts one holder more than its namers. Turning frees on
// recounts (SetFrees), which restores that for every hole, so a hole lost while
// frees were off survives its put. A block lost with its list after that
// recount and put again before any audit records it is the residual window: the
// put leaves it one holder short, the collector frees it once the put ages past
// the grace period while its parents still reference it, and an audit before
// then reports the undercount. A restore of lost blocks therefore audits first,
// as the payload restore does, or opens the Volume once with frees off, so
// frees turn on again through the recount.
//
// While the Volume's old generation is Open, Land keeps the settle's front
// invariant, as settle.go describes: it pushes onto the front each child a born
// block references outside the batch, and each block a root moves onto, when
// its list is unverified. A put of a stored block whose list is unverified
// writes the union of the list and the put's refs, marked, since a list may
// lack a child and referencing one more only keeps a block longer, takes the
// block off the run and the front, and pushes its unverified children. A
// refilled hole does the same with the list it writes back. A list that gains a
// child logs the child's up, as lander.logGained describes, unless the
// rollback switch makes the counts owe a recount instead. It refuses a hold
// onto a block the free parked with an AbsentError, and a put of one gives
// birth to it again, as Records.repark describes. While Sweeping, Land refuses a hold onto
// an unmarked block with an AbsentError, and a put of one gives birth to it
// again, as Records.rebirth describes: its old list's children outside the run
// lose the holder it gave them, through downs.
//
// A list is marked only from refs the writer read from content: an entry
// with RefsKnown. Another entry is copied: its refs came from a source's
// stored list, which may lack a child. Land keeps these invariants for one:
//
//  1. A copied entry never marks a list. Of a stored block it stores the
//     bytes and holds the block as a put again, and markStored skips it. A
//     marked list stays as it was, since content wrote it. An unverified
//     list becomes the union of the list and the copied refs, unmarked,
//     through unionCopied: both may lack a child, so a copy that repairs a
//     short list, such as a retried restore, keeps every child either one
//     names, and the union only keeps a block longer. A gained child is held
//     as markStored holds one, and checked through holdGained as a born
//     block's child is.
//  2. While Open, a copied entry of a block without a list, or with a zero
//     count and none, is born with its refs as an unverified list, through
//     Records.putCopied, which enters it in the run and on the front in the
//     same transaction. It joins the front at its birth whatever holds it,
//     a root, a parent in the batch or a parent outside it, so the walk
//     decodes it and pushes any child the copied refs lack before the flip.
//  3. While Open, a copied entry of a parked block keeps its stored list,
//     through Records.keepParked, and the block gains no child. A park that
//     kept its holds leaves the holders the list gives as they were, so
//     repark's releases are not logged. A released park's list holds
//     nothing, so the put gives that list's ups as a born block's, and
//     refuses a hidden child as one does. Its count is then absent, the
//     implied holder; with no holder in the batch, the down appendLogs logs
//     nets it to zero, which queues it.
//  4. A copied entry of a recorded hole refuses the Land with
//     block.ErrRefsUnknown, since only content refills a hole. While
//     Sweeping, a copied entry of a block hidden or without a list refuses
//     it with ErrSweeping, since no walk is left to check a copied list.
//  5. While Settled, a copied entry of a block without a list moves the
//     generation back to Open in the same transaction, through
//     Records.reopen, and is then born as in invariant 2: from the commit
//     on every free parks until a walk decodes the block.
//
// A Volume that is not adopted keeps no logs: Land writes the child lists and
// roots and appends nothing, and an adoption counts every holder from them. An
// adopting or adopted Volume refuses a block that references a child whose
// bytes it holds without a child list, and a root onto such a block, because
// the children that block references would hold nothing. While an adoption
// counts the Volume, Land also marks each block it gives birth to and records
// the block each root it moves held when the adoption began, as Adopt reads.
//
// Cost per call: the state record and, when an entry has no list, the
// holes-clear mark, one point read; one batched read of the entries' child list
// records and one of the count records of those without a list and, on a
// Volume that keeps the logs, of the stored blocks it holds, and, for
// one without a list while that mark is absent, its hole record; one
// batched read of the child list records of the distinct children the born
// blocks name outside the batch and, when any is unlisted, one batched block
// existence read, with one up per naming; per moved root, its entry and its
// lease index record, and per distinct lease the roots name, its record.
// While the generation is not Settled, each child list record it reads
// returns its value, and per stored block it puts while
// Open, its list record, which it may rewrite, with one list read per child
// of a rewritten one, and per stored block a copied entry puts, its list
// record, which it rewrites when the copy names a child an unverified list
// lacks, and per listed block it holds or puts, its count
// record and, for a zero one, its parked key; while Sweeping, one run entry
// read per unverified list it meets. On an adopted Volume, one queue delete
// per stored block it holds at zero, then one up page and one down page per
// logPageKeys keys, and the state record. While Open, a call that pushes a
// block onto the front reads and writes the add revision once. Nothing in it
// scans: every read is a point read or a batch.
// A move that requires its blocks held adds the reads requireTree describes.
func Land(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	now time.Time,
	entries []*block.PutBatchEntry,
	puts PutHold,
	moves ...BucketRoots,
) ([]bool, error) {
	// Read the log positions and adoption.
	state, err := rec.GetState(ctx)
	if err != nil {
		return nil, err
	}
	l := &lander{
		rec:           rec,
		blocks:        blocks,
		state:         state,
		logs:          state.GetAdoption() != Adoption_ADOPTION_UNADOPTED,
		partial:       puts.Partial,
		defaultAbsent: puts.DefaultAbsent,
		ignorePeer:    puts.IgnorePeerHeld,
		adopting:      state.GetAdoption() == Adoption_ADOPTION_ADOPTING,
		gen:           state.GetGeneration(),
		now:           now.UnixMilli(),
		born:          make(map[string]*bornBlock),
		touched:       make(map[string]*block.PutBatchEntry),
	}

	// Check every root before writing anything.
	held := make([][]*block.BlockRef, len(moves))
	attested := make([][]bool, len(moves))
	for i, move := range moves {
		if held[i], attested[i], err = l.checkRoots(ctx, move.BucketID, move.Roots); err != nil {
			return nil, err
		}
	}

	// Read each move's attest gate before writing anything.
	attestable := make([]bool, len(moves))
	for i, move := range moves {
		if attestable[i], err = readAttestGate(ctx, move); err != nil {
			return nil, err
		}
	}

	// Record the blocks the roots move onto, whose counts the puts' count
	// batch reads, then store the entries and find the blocks they give
	// birth to.
	if l.logs {
		for _, move := range moves {
			for _, root := range move.Roots {
				if !root.Ref.GetEmpty() {
					l.holds.roots = append(l.holds.roots, BlockKey(root.Ref))
				}
			}
		}
	}
	existed, err := l.putEntries(ctx, entries)
	if err != nil {
		return nil, err
	}

	// Require the trees the strict moves reach held.
	for i, move := range moves {
		if err := l.requireMoveHeld(ctx, move, held[i]); err != nil {
			return nil, err
		}
	}

	// Mark or union the unverified lists of the stored blocks put again.
	if err := l.relistStored(ctx); err != nil {
		return nil, err
	}

	// Count the holders the born blocks give their children.
	if err := l.holdChildren(ctx); err != nil {
		return nil, err
	}

	// Move the roots.
	for i, move := range moves {
		for j, root := range move.Roots {
			if err := l.moveRoot(ctx, move.BucketID, root, held[i][j], attested[i][j], attestable[i]); err != nil {
				return nil, err
			}
		}
	}

	// Refuse or count the born blocks nothing holds.
	if err := l.requirePutsHeld(ctx, puts); err != nil {
		return nil, err
	}

	// Dequeue the stored blocks it holds and append the logs, then write the
	// state if anything changed it.
	if err := l.appendLogs(ctx, now); err != nil {
		return nil, err
	}
	if l.dirty {
		if err := rec.SetState(ctx, state); err != nil {
			return nil, err
		}
	}
	return existed, nil
}

// bornBlock is a block a Land stores for the first time.
type bornBlock struct {
	// ref is the block.
	ref *block.BlockRef
	// children is its child list.
	children []*block.BlockRef
	// holders counts the holders the batch gives it.
	holders int
	// counted reports that its count records holders from before the put.
	counted bool
	// reput reports that the store held its bytes without a child list, so
	// holders the store cannot see may reference it.
	reput bool
	// reborn reports that the block was unmarked, so the put gives birth to
	// it again.
	reborn bool
	// repark reports that the free parked the block, so the put gives birth
	// to it again.
	repark bool
	// copied reports that the put named children it copied rather than
	// read from content, so Land writes them as an unverified list the
	// settle checks, as Land describes.
	copied bool
	// keep reports a copied put of a parked block, which keeps its stored
	// list: children is nil, and the list gives its children no new holder.
	keep bool
	// absent is the policy the entry's writer declared for its absent
	// children, as lander.entryAbsent returns it.
	absent AbsentPolicy
	// held are the held-only children of a format 13 born block.
	held []*block.BlockRef
	// recovered reports that this born block replaced a format 13 recovered
	// hole (holeRecovered), whose hole record must be deleted at birth.
	recovered bool
	// written reports that its child list was written.
	written bool
}

// lander is the state of one Land call.
type lander struct {
	// rec are the liveness records.
	rec *Records
	// blocks stores the block bytes.
	blocks block.StoreOps
	// state is the state record, which Land writes when dirty is set.
	state *LivenessState
	// dirty reports that the Land changed state: a reopen, or logs appended
	// while the state record holds the log heads. In the LogHeads layout a
	// put that only logs leaves the state record unwritten, so it stays out
	// of the read set of each upkeep slice that reads only the state.
	dirty bool
	// logs reports that the Volume is adopting or adopted, so it keeps the
	// up and down logs.
	logs bool
	// partial lets a born block hold a hidden child, as PutHold.Partial
	// describes.
	partial bool
	// adopting reports that an adoption is counting the Volume, so Land marks
	// the blocks it gives birth to and the roots it moves, as Adopt reads.
	adopting bool
	// defaultAbsent is PutHold.DefaultAbsent for format 13 walk children.
	defaultAbsent AbsentPolicy
	// ignorePeer is PutHold.IgnorePeerHeld: an entry's PeerHeld declaration
	// lands its absent children by defaultAbsent.
	ignorePeer bool
	// gen is the Volume's generation, which decides the settle's barrier.
	gen Generation
	// now is the Land's time in Unix milliseconds, against which a root's
	// lease must be live.
	now int64
	// leases caches whether each lease a root references is live at now.
	leases map[string]bool
	// touched maps the block keys of the entries already stored, each held
	// as a born put is, to the last entry that put it.
	touched map[string]*block.PutBatchEntry
	// stored are the first entries of the blocks stored with a child list,
	// whose lists markStored checks.
	stored []*block.PutBatchEntry
	// kept are the copied entries of blocks stored with a child list, parked
	// ones included, whose stored lists stay as they were and hold their
	// children, as requirePutsHeld reads.
	kept []*block.PutBatchEntry
	// copiedStored are the first copied entries of the blocks stored with a
	// child list, not parked, whose unverified lists unionCopied extends.
	copiedStored []*block.PutBatchEntry
	// holds are the root targets and the zero counts classifyPuts reads for
	// the stored blocks the Land holds, which it dequeues.
	holds zeroHolds
	// refills are the entries that put a recorded hole, whose child lists
	// Land writes back.
	refills []*block.PutBatchEntry
	// born are the born blocks by block key.
	born map[string]*bornBlock
	// order are the born blocks in entry order.
	order []*bornBlock
	// up and down are the block keys gaining and losing a holder.
	up, down [][]byte
}

// stageHeld is BucketRoots.StageHeld.
type stageHeld = func(ctx context.Context, ref *block.BlockRef) (bool, error)

// checkRoots refuses a root named twice, or one whose Previous differs from
// the block it names, and returns the block each root names and whether it is
// attested, holding nothing.
func (l *lander) checkRoots(ctx context.Context, bucketID string, roots []block.NamedRoot) ([]*block.BlockRef, []bool, error) {
	// A change that moves one root name twice is refused whole, before
	// anything lands. The name set keeps the check linear in the roots.
	held := make([]*block.BlockRef, len(roots))
	attested := make([]bool, len(roots))
	names := make(map[string]struct{}, len(roots))
	for i, root := range roots {
		// Refuse a name the change moves twice.
		if _, ok := names[root.Name]; ok {
			return nil, nil, errors.Errorf("root %q moves twice in one change", root.Name)
		}
		names[root.Name] = struct{}{}

		// Compare the named block, held or attested, with the writer's
		// Previous.
		entry, err := l.rec.GetRoot(ctx, bucketID, root.Name)
		if err != nil {
			return nil, nil, err
		}
		if entry != nil {
			if held[i], _, err = ParseBlockKey(entry.TargetKey()); err != nil {
				return nil, nil, err
			}
			attested[i] = entry.GetHeld() == nil
		}
		if !SameRef(held[i], root.Previous) {
			return nil, nil, block.RootMoved(root.Name)
		}

		// Refuse a root onto a lease that is not live.
		if root.Lease != "" && !root.Ref.GetEmpty() {
			if err := l.checkLease(ctx, root.Lease); err != nil {
				return nil, nil, err
			}
		}
	}
	return held, attested, nil
}

// checkLease returns ErrLeaseLapsed unless the lease id is live at the Land's
// time, reading its record once per Land.
func (l *lander) checkLease(ctx context.Context, id string) error {
	// Read the lease once.
	live, ok := l.leases[id]
	if !ok {
		var err error
		if live, err = l.rec.LeaseLive(ctx, id, l.now); err != nil {
			return err
		}
		if l.leases == nil {
			l.leases = make(map[string]bool)
		}
		l.leases[id] = live
	}

	// Refuse a lease that is not live.
	if !live {
		return errors.Wrap(ErrLeaseLapsed, id)
	}
	return nil
}

// ErrSweeping is returned by Land for a copied put of a block the Volume
// does not store while it sweeps: no walk is left to check the copied list
// before the flip, and a reopen then could undo a sweep in progress. It wraps
// block.ErrRefsUnknown; the writer retries once the generation moves, which
// a Volume does for a background writer and leaves to a foreground one.
var ErrSweeping = errors.Wrap(block.ErrRefsUnknown, "the volume is sweeping")

// putEntries stores the entries' bytes and the child lists of the blocks
// they give birth to, and evicts the tombstones' bytes.
func (l *lander) putEntries(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	// Build each entry's ref and sort its block: stored, a refilled hole,
	// or born.
	var holds *zeroHolds
	if l.logs {
		holds = &l.holds
	}
	err := classifyPuts(ctx, l.rec, l.blocks, entries, holds, func(entry *block.PutBatchEntry, kind putKind) error {
		key := string(BlockKey(entry.Ref))
		copied := !entry.RefsKnown
		switch {
		case kind == putRefill && copied:
			return errors.Wrapf(block.ErrRefsUnknown, "copied put of the hole %s", entry.Ref.MarshalString())
		case kind == putRefill:
			l.refills = append(l.refills, entry)
			l.touched[key] = entry
		case kind == putStored:
			if copied {
				l.kept = append(l.kept, entry)
				l.copiedStored = append(l.copiedStored, entry)
			} else {
				l.stored = append(l.stored, entry)
			}
			l.touched[key] = entry
		case copied && kind == putParked:
			b := &bornBlock{ref: entry.Ref, repark: true, keep: true}
			l.born[key] = b
			l.order = append(l.order, b)
			l.kept = append(l.kept, entry)
		case copied && l.gen == Generation_GENERATION_SWEEPING:
			return errors.Wrapf(ErrSweeping, "copied put of %s", entry.Ref.MarshalString())
		case copied && l.gen == Generation_GENERATION_SETTLED:
			// Reopen the Volume, then store the block as an Open Volume does.
			// The reopen keeps these invariants, which Records.reopen
			// details:
			//  - No free deletes a block a holder reaches through a copied
			//    list: the generation is Open from this transaction's commit,
			//    so every free parks, and the Volume flips only after a walk
			//    decodes this block from the front.
			//  - A Settled Volume has no run, front, park or unmarked count,
			//    so the reopen writes only the generation and the run's
			//    completeness, and the block's birth through putCopied
			//    writes the rest exactly as it would on a Volume Open all
			//    along.
			//  - A child the copied list lacks, freed under Settled, is the
			//    one state an Open Volume never reaches: the walk finds it
			//    absent and keeps it on the front, and the flip waits on it
			//    as on any block a read may still fill.
			if err := l.rec.reopen(ctx, l.state); err != nil {
				return err
			}
			l.gen = Generation_GENERATION_OPEN
			l.dirty = true
			fallthrough
		default:
			b := &bornBlock{
				ref:       entry.Ref,
				children:  normalizeChildren(entry.Refs),
				held:      normalizeChildren(entry.HeldRefs),
				counted:   kind == putCounted || kind == putRecoveredCounted,
				reborn:    kind == putReborn,
				repark:    kind == putRepark || kind == putParked,
				copied:    copied,
				absent:    l.entryAbsent(entry),
				recovered: kind == putRecovered || kind == putRecoveredCounted,
			}
			l.born[key] = b
			l.order = append(l.order, b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Store the bytes, which also evicts the tombstones' bytes, then write the
	// child lists of the refilled holes back. A list gives its children
	// holders their counts lack, outside an adoption or where its count
	// already passed it, so it logs them as a birth does, and dequeues each
	// at zero: the free trusts a queue entry to prove no namer since the
	// block ripened, and the up nets only after it. It holds each as a born
	// block's child too, so a hidden one refuses the Land.
	existed, err := l.blocks.PutBlockBatch(ctx, entries)
	if err != nil {
		return nil, err
	}
	for _, entry := range l.refills {
		children, held, err := l.rec.refill(ctx, entry)
		if err != nil {
			return nil, err
		}
		list := BlockKey(entry.Ref)
		if l.rec.HeldFormat() {
			ups, err := l.holdRefilledHeld(ctx, list, children, held, l.entryAbsent(entry))
			if err != nil {
				return nil, err
			}
			for _, key := range ups {
				if l.logged(list, key) {
					l.up = append(l.up, key)
				}
			}
			continue
		}
		if err := l.holdRefilled(ctx, children); err != nil {
			return nil, err
		}
		for _, child := range children {
			key := BlockKey(child)
			if !l.logged(list, key) {
				continue
			}
			l.up = append(l.up, key)
			if err := l.dequeue(ctx, key); err != nil {
				return nil, err
			}
		}
	}

	// Write each born block's child list once, and drop the evicted blocks'
	// proofs. A born block whose bytes were stored already is a reput.
	for i, entry := range entries {
		if entry == nil {
			continue
		}
		if entry.Tombstone {
			if err := l.rec.DeleteProof(ctx, entry.Ref); err != nil {
				return nil, err
			}
			continue
		}
		b, ok := l.born[string(BlockKey(entry.Ref))]
		if !ok || b.written {
			continue
		}
		b.written = true
		b.reput = i < len(existed) && existed[i] && !b.reborn && !b.repark

		// A block parked or unmarked again releases the holders its old list
		// gave. While adopting, the count skips a born block, so the tally
		// holds those holders only for the children the count passed
		// already.
		list := BlockKey(b.ref)
		if b.repark {
			children, holds, err := l.rec.repark(ctx, l.state, BlockKey(b.ref))
			if err != nil {
				return nil, err
			}
			switch {
			case holds && !b.keep:
				l.down = l.appendLogged(l.down, list, children)
			case !holds && b.keep:
				// A released park's list holds nothing, so the kept list
				// gives its ups as a born block's does, and holdChildren
				// refuses a hidden child.
				if l.rec.HeldFormat() {
					ch, _, err := l.rec.GetEdges(ctx, b.ref)
					if err != nil {
						return nil, err
					}
					b.children, b.held = ch.Walk, ch.Held
				} else if b.children, _, err = l.rec.GetChildren(ctx, b.ref); err != nil {
					return nil, err
				}
			}
		}
		if b.reborn {
			released, err := l.rec.rebirth(ctx, b.ref)
			if err != nil {
				return nil, err
			}
			l.down = l.appendLogged(l.down, list, released)
		}
		if l.rec.HeldFormat() && !b.keep {
			if err := l.rec.revokeUnowedAtBirth(ctx, list); err != nil {
				return nil, err
			}
			if b.recovered {
				if err := l.rec.tx.Delete(ctx, l.rec.key(kindHole, list)); err != nil {
					return nil, err
				}
			}
		}
		switch {
		case b.keep:
			// The stored list stays. Kept holds stay with it, so the put
			// logs neither the downs repark released nor ups; released
			// ones come back through the ups of b.children.
			err = l.rec.keepParked(ctx, BlockKey(b.ref))
		case b.copied:
			err = l.rec.putCopied(ctx, b.ref, b.children)
		case l.rec.HeldFormat() && len(b.held) != 0:
			err = l.rec.PutEdges(ctx, b.ref, b.children, b.held)
		default:
			err = l.rec.PutChildren(ctx, b.ref, b.children)
		}
		if err != nil {
			return nil, err
		}
		// A block born from content while Open leaves the front and the
		// unmarked run, where a walk, held edge, or unrefListless pop pushed
		// it: its marked list is now current, so leaving kindUnmarked would
		// let sweepSlice delete a live block after the flip.
		if !b.copied && !b.keep && l.gen == Generation_GENERATION_OPEN {
			bkey := BlockKey(b.ref)
			if err := l.rec.tx.Delete(ctx, l.rec.key(kindFront, bkey)); err != nil {
				return nil, err
			}
			if err := l.rec.tx.Delete(ctx, l.rec.key(kindUnmarked, bkey)); err != nil {
				return nil, err
			}
		}
		if l.adopting && !b.keep {
			if err := l.rec.tx.Set(ctx, l.rec.key(kindAdoptBorn, BlockKey(b.ref)), nil); err != nil {
				return nil, err
			}
		}
	}
	return existed, nil
}

// putKind is what the liveness records hold for a block a put references.
type putKind int

const (
	// putBorn is a block without a child list: the put gives birth to it.
	putBorn putKind = iota
	// putCounted is a block without a child list whose count outlived it
	// with holders, as when the store lost its bytes and list while a
	// parent still references it: the put gives birth to it, and the count
	// holds it.
	putCounted
	// putStored is a block with a child list, stored already.
	putStored
	// putRefill is a hole the audit recorded, stored too: the put writes its
	// child list back.
	putRefill
	// putRecovered is a format 13 recovered pending hole ('r'): its put is a
	// birth (even for a copied put) that consumes the implied holder and clears
	// the hole record.
	putRecovered
	// putRecoveredCounted is putRecovered whose count record already holds
	// live holders, so the birth is held without a root in the same Land.
	putRecoveredCounted
	// putReborn is a block the settle unmarked: the put gives birth to it
	// again, as Records.rebirth describes.
	putReborn
	// putRepark is a block the free parked while Open, or one without a
	// list left with a zero count: the put gives birth to it again, as
	// Records.repark describes.
	putRepark
	// putParked is a block with a child list the free parked while Open:
	// the put gives birth to it again, as Records.repark describes, and a
	// copied put keeps its list.
	putParked
)

// classifyPuts checks each put entry and fills an empty ref from its data, and
// calls fn, in entry order, with the first entry of each block the entries put
// and what the records hold for it, skipping nil entries and tombstones. It
// reads the blocks' child lists in one batch, whether the Volume records any
// hole once, at the first block without a child list, and a block's hole record
// only when one does, so a put into a Volume without a hole, the usual case,
// reads no hole record per block, then the counts of the blocks without a list
// in one batch. Until the generation is Settled it reads whether each listed
// block is hidden, as Records.Hidden describes.
//
// When holds is set, the same count batch reads the count of each block outside
// the batch a born block or a refilled hole references or a root moves onto,
// and of each block the batch stores again, and holds.zeros records each at
// zero, so Land dequeues them with no read of its own.
func classifyPuts(
	ctx context.Context,
	rec *Records,
	blocks block.StoreOps,
	entries []*block.PutBatchEntry,
	holds *zeroHolds,
	fn func(entry *block.PutBatchEntry, kind putKind) error,
) error {
	// Check each entry and build its ref, once per block.
	seen := make(map[string]struct{}, len(entries))
	puts := make([]*block.PutBatchEntry, 0, len(entries))
	keys := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		if entry == nil || entry.Tombstone {
			continue
		}
		if len(entry.Data) == 0 {
			return block.ErrEmptyBlock
		}
		if entry.Ref.GetEmpty() {
			ref, err := block.BuildBlockRef(entry.Data, &block.PutOpts{HashType: blocks.GetHashType()})
			if err != nil {
				return err
			}
			entry.Ref = ref
		}
		key := BlockKey(entry.Ref)
		if _, ok := seen[string(key)]; ok {
			continue
		}
		seen[string(key)] = struct{}{}
		puts = append(puts, entry)
		keys = append(keys, key)
	}

	// A Land that only moves roots still reads its roots' counts below, so
	// it dequeues a block at zero that a root now holds. The free proves no
	// late holder by that queue entry.
	if len(puts) == 0 && (holds == nil || len(holds.roots) == 0) {
		return nil
	}

	// Read the child lists in one batch.
	reads := make([][]byte, len(keys))
	for i, key := range keys {
		reads[i] = rec.key(kindChildren, key)
	}
	var listed []bool
	var err error
	if len(reads) != 0 {
		if listed, err = kvtx.ExistsBatch(ctx, rec.tx, reads); err != nil {
			return err
		}
	}

	// Sort each block by its list, then by whether it is a recorded hole or
	// unmarked, leaving the rest to their counts. A block with no list reads
	// its hole key only while the holes-clear mark is absent, so a put of
	// new blocks reads one key for the batch, and no seek under the writer.
	kinds := make([]putKind, len(puts))
	counted := reads[:0]
	var countedAt []int
	var holesRead, holes bool
	for i, key := range keys {
		if listed[i] {
			if kinds[i], err = listedPut(ctx, rec, puts[i].Ref); err != nil {
				return err
			}
			continue
		}
		if !holesRead {
			if holes, err = rec.holesOpen(ctx); err != nil {
				return err
			}
			holesRead = true
		}
		hole := false
		var holeVal []byte
		if holes {
			if holeVal, hole, err = rec.tx.Get(ctx, rec.key(kindHole, key)); err != nil {
				return err
			}
		}
		if hole {
			if rec.HeldFormat() && bytes.Equal(holeVal, holeRecovered) {
				kinds[i] = putRecovered
				counted = append(counted, rec.key(kindCount, key))
				countedAt = append(countedAt, i)
			} else {
				kinds[i] = putRefill
			}
			continue
		}
		unmarked, err := rec.Unmarked(ctx, key)
		if err != nil {
			return err
		}
		if unmarked {
			kinds[i] = putReborn
			continue
		}
		counted = append(counted, rec.key(kindCount, key))
		countedAt = append(countedAt, i)
	}

	// Read the counts in one batch, with those of the blocks holds asks for.
	held := holds.gather(rec, puts, keys, kinds, seen)
	counted = append(counted, held...)
	if len(counted) != 0 {
		values, found, err := kvtx.GetBatch(ctx, rec.tx, counted)
		if err != nil {
			return err
		}
		for j, i := range countedAt {
			if kinds[i] == putRecovered {
				if found[j] {
					if _, rev := decodeRevokeRecord(values[j]); !rev {
						holders, _, decErr := decodeHolders(values[j])
						if decErr != nil {
							return decErr
						}
						if holders != 0 {
							kinds[i] = putRecoveredCounted
						}
					}
				}
				continue
			}
			if kinds[i], err = unlistedPut(values[j], found[j]); err != nil {
				return err
			}
		}
		if err := holds.note(rec, held, values[len(countedAt):], found[len(countedAt):]); err != nil {
			return err
		}
	}
	for i, entry := range puts {
		if err := fn(entry, kinds[i]); err != nil {
			return err
		}
	}
	return nil
}

// zeroHolds gathers the count records a Land reads in classifyPuts' count
// batch, so it can dequeue each stored block it holds at zero with no read
// of its own. A nil zeroHolds, as RefillBlocks and a Volume without the logs
// pass, reads nothing more.
type zeroHolds struct {
	// roots are the block keys the moved roots move onto.
	roots [][]byte
	// zeros maps the block key of each gathered block at zero holders to the
	// ripe sequence its queue entry is keyed by.
	zeros map[string]uint64
}

// gather returns the count record keys the Land reads for holds: of each child
// outside the batch a born put or a refill references, each root target outside
// the batch, and each block the batch stores again, a refilled hole among them.
// kinds holds each put's kind, with the blocks whose counts are not read yet
// still putBorn, which is born like every kind their counts can give. A key
// named twice is read twice, which costs less than a map to find it. The keys
// share one allocation, built from each child's hash with no block key of its
// own.
func (h *zeroHolds) gather(rec *Records, puts []*block.PutBatchEntry, keys [][]byte, kinds []putKind, seen map[string]struct{}) [][]byte {
	// Without holds, nothing.
	if h == nil {
		return nil
	}

	// Size one buffer for every key.
	head := len(rec.prefix) + 1
	size, n := 0, len(h.roots)
	for _, key := range h.roots {
		size += head + len(key)
	}
	for i, entry := range puts {
		if kinds[i] == putStored || kinds[i] == putRefill {
			size, n = size+head+len(keys[i]), n+1
		}
		if kinds[i] == putStored {
			continue
		}
		for _, child := range entry.Refs {
			size, n = size+head+1+len(child.GetHash().GetHash()), n+1
		}
	}

	// Append each key's block key after the prefix and the kind, dropping
	// an outside block the batch stores.
	buf := make([]byte, 0, size)
	held := make([][]byte, 0, n)
	add := func(start int, outside bool) {
		if outside {
			if _, ok := seen[string(buf[start+head:])]; ok {
				buf = buf[:start]
				return
			}
		}
		held = append(held, buf[start:len(buf):len(buf)])
	}
	for i, entry := range puts {
		if kinds[i] == putStored || kinds[i] == putRefill {
			start := len(buf)
			buf = append(append(append(buf, rec.prefix...), kindCount), keys[i]...)
			add(start, false)
		}
		if kinds[i] == putStored {
			continue
		}
		for _, child := range entry.Refs {
			if child.GetEmpty() {
				continue
			}
			start, hash := len(buf), child.GetHash()
			buf = append(append(buf, rec.prefix...), kindCount, byte(hash.GetHashType())) //nolint:gosec // hash types fit in a byte.
			buf = append(buf, hash.GetHash()...)
			add(start, true)
		}
	}
	for _, key := range h.roots {
		start := len(buf)
		buf = append(append(append(buf, rec.prefix...), kindCount), key...)
		add(start, true)
	}
	return held
}

// note records, for each count key of held read with its value and whether
// it was found, the ripe sequence of each block it finds at zero holders.
func (h *zeroHolds) note(rec *Records, held, values [][]byte, found []bool) error {
	head := len(rec.prefix) + 1
	for i, key := range held {
		if !found[i] {
			continue
		}
		holders, ripe, err := decodeHolders(values[i])
		if err != nil {
			return err
		}
		if holders != 0 {
			continue
		}
		if h.zeros == nil {
			h.zeros = make(map[string]uint64)
		}
		h.zeros[string(key[head:])] = ripe
	}
	return nil
}

// unlistedPut returns what a put of a block with neither a child list, a hole
// record nor an empty run entry does, from its count record value. It keeps
// this invariant: a put leaves no record that lets the collector free or sweep
// the block it stores without a later release. Two records can outlive a lost
// list and do so. An empty run entry while Sweeping is one, since the sweep
// deletes every block it references whatever the block's list or count, so
// classifyPuts gives an unmarked block birth again, as Records.rebirth
// describes, whatever its count. A zero count is the other, left when the store
// lost a Dead block's list while its count, queue entry, front entry, parked
// key and run entry outlived it, so the put reparks such a block, as
// Records.repark describes. Neither takes an extra holder for bytes stored
// without a list, since the block's count recorded what holds it.
func unlistedPut(count []byte, found bool) (putKind, error) {
	// A block with no count or only a queued revocation is born; one with
	// live holders is born held.
	if !found {
		return putBorn, nil
	}
	if _, rev := decodeRevokeRecord(count); rev {
		return putBorn, nil
	}
	holders, _, err := decodeHolders(count)
	if err != nil {
		return putBorn, err
	}
	if holders != 0 {
		return putCounted, nil
	}
	return putRepark, nil
}

// listedPut returns what a put of ref, a block with a child list, does: a
// hidden block is born again, unmarked while Sweeping or parked while Open,
// and any other is stored already.
func listedPut(ctx context.Context, rec *Records, ref *block.BlockRef) (putKind, error) {
	// A block that reads present is stored already.
	hidden, err := rec.Hidden(ctx, ref)
	if err != nil || !hidden {
		return putStored, err
	}

	// A hidden one is parked while Open and unmarked otherwise.
	gen, err := rec.generation(ctx)
	if err == nil && gen == Generation_GENERATION_OPEN {
		return putParked, nil
	}
	return putReborn, err
}

// refill writes back the child list of the recorded hole entry puts, from
// its content, deletes its hole record and returns its walk and held children,
// whose counts lack the hole's holder, as kindHole describes. While the
// generation is Open, the block leaves the run and the front, and its
// unverified children join the front.
func (r *Records) refill(ctx context.Context, entry *block.PutBatchEntry) ([]*block.BlockRef, []*block.BlockRef, error) {
	// Write the list back and drop the hole record.
	key := BlockKey(entry.Ref)
	children := normalizeChildren(entry.Refs)
	held := normalizeChildren(entry.HeldRefs)
	if r.heldFormat && len(held) != 0 {
		if err := r.PutEdges(ctx, entry.Ref, children, held); err != nil {
			return nil, nil, err
		}
	} else if err := r.PutChildren(ctx, entry.Ref, children); err != nil {
		return nil, nil, err
	}
	if err := r.tx.Delete(ctx, r.key(kindHole, key)); err != nil {
		return nil, nil, err
	}
	if err := r.revokeUnowedAtBirth(ctx, key); err != nil {
		return nil, nil, err
	}

	// Keep the front invariant while the generation is Open.
	gen, err := r.generation(ctx)
	if err != nil || gen != Generation_GENERATION_OPEN {
		return children, held, err
	}
	return children, held, r.markedYoung(ctx, key, packChildren(nil, children), nil)
}

// adoptCounted reports whether the adoption that state records has counted
// the holder the child list of the block at list gives its child: the count
// passes the lists in key order after the roots, and each list's children in
// key order, and its cursor moves in the transaction that counts them, so a
// Land's transaction reads exactly which holders it holds. A timed slice may
// stop inside a list, which the cursor's List and Child record: the count
// gave List's children through Child their holders, and none after.
//
// Invariant: each holder is counted exactly once, by the recount when the
// predicate is false as the Land runs, or by the Land's logs when it is
// true, since the recount reads the list as the Land leaves it.
func adoptCounted(state *LivenessState, list, child []byte) bool {
	cur := state.GetAdoptCursor()
	switch cur.GetPhase() {
	case AdoptPhase_ADOPT_PHASE_CHILDREN:
		if bytes.Compare(list, cur.GetAfter()) <= 0 {
			return true
		}
		return bytes.Equal(list, cur.GetList()) && bytes.Compare(child, cur.GetChild()) <= 0
	case AdoptPhase_ADOPT_PHASE_SETTLE:
		return true
	default:
		return false
	}
}

// logged reports whether the logs carry the holder the list of the block at
// list gives child: always on a Volume that keeps the logs outside an
// adoption, while adopting once the count has passed that holder, and never
// on a Volume without the logs.
func (l *lander) logged(list, child []byte) bool {
	return l.logs && (!l.adopting || adoptCounted(l.state, list, child))
}

// appendLogged appends to keys each of the children the list of the block at
// list gives a holder that logged reports the logs carry.
func (l *lander) appendLogged(keys [][]byte, list []byte, children [][]byte) [][]byte {
	for _, child := range children {
		if l.logged(list, child) {
			keys = append(keys, child)
		}
	}
	return keys
}

// relistStored updates the unverified lists of the stored blocks the Land
// puts again: while Open it marks the union with the refs of those put from
// content, through markStored, and in any generation it unions the refs of
// those put from a copy, through unionCopied.
func (l *lander) relistStored(ctx context.Context) error {
	if l.gen == Generation_GENERATION_OPEN {
		for _, entry := range l.stored {
			if err := l.markStored(ctx, entry); err != nil {
				return err
			}
		}
	}
	for _, entry := range l.copiedStored {
		if err := l.unionCopied(ctx, entry); err != nil {
			return err
		}
	}
	return nil
}

// markStored marks the unverified list of the stored block entry puts
// again, while the generation is Open, as Land describes.
func (l *lander) markStored(ctx context.Context, entry *block.PutBatchEntry) error {
	// A marked list was written from content.
	key := BlockKey(entry.Ref)
	value, listed, err := l.rec.tx.Get(ctx, l.rec.key(kindChildren, key))
	if err != nil || !listed || listMarked(value) {
		return err
	}

	// On format 13, include held-only edges, route gained edges through
	// holdEdges, and record hole namers for existing hole/pending children.
	if l.rec.HeldFormat() {
		return l.markStoredHeld(ctx, key, value, entry)
	}

	// Write the union, marked, and keep the front invariant. The gained
	// children are read from the old list after the write.
	old := bytes.Clone(listKeys(value))
	packed, gained, err := l.rec.mergeList(ctx, key, value, EncodeChildren(entry.Refs))
	if err != nil {
		return err
	}

	// A gained child lacks the holder the list now gives it, which the put
	// logs, as logGained describes.
	if gained {
		if err := l.holdGained(ctx, key, old, packed, l.entryAbsent(entry)); err != nil {
			return err
		}
		if err := l.logGained(ctx, key, old, packed); err != nil {
			return err
		}
	}
	return l.rec.markedYoung(ctx, key, packed, nil)
}

// markStoredHeld marks an unverified list on a format 13 store, writing any
// held-only sidecar, routing gained edges through holdEdges, and recording
// hole namers for old children that are holes or pending.
func (l *lander) markStoredHeld(ctx context.Context, key, value []byte, entry *block.PutBatchEntry) error {
	// Compute the walk union, held-only set, and full union.
	old := bytes.Clone(listKeys(value))
	walkUnion, err := unionChildren(old, EncodeChildren(entry.Refs))
	if err != nil {
		return err
	}
	heldOnly, err := subtractChildren(EncodeChildren(entry.HeldRefs), walkUnion)
	if err != nil {
		return err
	}
	allUnion, err := unionChildren(walkUnion, heldOnly)
	if err != nil {
		return err
	}

	// Route any gained walk or held-only edges through holdEdges before writing.
	if !bytes.Equal(allUnion, old) {
		if err := l.holdGainedHeld(ctx, key, old, walkUnion, heldOnly, l.entryAbsent(entry)); err != nil {
			return err
		}
	}

	// Write the marked list and held-only sidecar.
	if len(heldOnly) != 0 {
		if err := l.rec.tx.Set(ctx, l.rec.key(kindHeld, key), heldOnly); err != nil {
			return err
		}
		if err := l.rec.tx.Set(ctx, l.rec.key(kindChildren, key), append(bytes.Clone(listMarkHeld), allUnion...)); err != nil {
			return err
		}
	} else {
		if err := l.rec.tx.Delete(ctx, l.rec.key(kindHeld, key)); err != nil {
			return err
		}
		if err := l.rec.tx.Set(ctx, l.rec.key(kindChildren, key), append(bytes.Clone(listMark), walkUnion...)); err != nil {
			return err
		}
	}

	// Record hole namers for old children that are already holes or pending,
	// log ups for gained children, and keep the front and Foreign invariants.
	if err := l.rec.putHoleNamersForOld(ctx, key, old); err != nil {
		return err
	}
	if !bytes.Equal(allUnion, old) {
		if err := l.logGained(ctx, key, old, allUnion); err != nil {
			return err
		}
	}
	if err := l.rec.markedYoung(ctx, key, walkUnion, nil); err != nil {
		return err
	}
	return l.rec.pushHeldOwed(ctx, l.blocks, heldOnly)
}

// putHoleNamersForOld writes kindHoleNamer for any child in the packed key list
// old that currently has a kindHole or kindPending record.
func (r *Records) putHoleNamersForOld(ctx context.Context, parentKey, old []byte) error {
	// Decode the old child keys.
	var keys [][]byte
	if err := eachKey(old, func(ck []byte) error {
		keys = append(keys, bytes.Clone(ck))
		return nil
	}); err != nil || len(keys) == 0 {
		return err
	}

	// Batch-check kindHole and kindPending for every old child.
	reads := make([][]byte, len(keys)*2)
	for i, ck := range keys {
		reads[i*2] = r.key(kindHole, ck)
		reads[i*2+1] = r.key(kindPending, ck)
	}
	exists, err := kvtx.ExistsBatch(ctx, r.tx, reads)
	if err != nil {
		return err
	}
	for i, ck := range keys {
		if exists[i*2] || exists[i*2+1] {
			if err := r.putHoleNamer(ctx, ck, parentKey); err != nil {
				return err
			}
		}
	}
	return nil
}

// unionCopied writes the union of the unverified list of the stored block a
// copied entry puts again and the entry's refs, unmarked, as Land describes.
// A marked list stays: content wrote it. While Sweeping and Settled every
// list is marked, so only an Open or unadopted Volume writes a union. A
// gained child is held as markStored holds one.
func (l *lander) unionCopied(ctx context.Context, entry *block.PutBatchEntry) error {
	// Leave a missing or marked list.
	key := BlockKey(entry.Ref)
	value, listed, err := l.rec.tx.Get(ctx, l.rec.key(kindChildren, key))
	if err != nil || !listed || listMarked(value) {
		return err
	}

	// Write the union when the copy names a child the list lacks.
	old := listKeys(value)
	union, err := unionChildren(old, EncodeChildren(entry.Refs))
	if err != nil || bytes.Equal(union, old) {
		return err
	}
	if err := l.holdGained(ctx, key, old, union, l.entryAbsent(entry)); err != nil {
		return err
	}
	if err := l.rec.tx.Set(ctx, l.rec.key(kindChildren, key), union); err != nil {
		return err
	}

	// Count the gained children's holder as markStored does.
	return l.logGained(ctx, key, bytes.Clone(old), union)
}

// logGained gives the children the stored block at key's list gains, from
// the encoded list old to union, the holder the list now gives them, on a
// Volume that keeps the logs: the put logs each one's up, except while an
// adoption has not counted that child of the list yet, since the count
// reads the union then. Under RecountOnRewrite an adopted Volume's counts instead owe a
// recount, as before the rewrite logged ups.
//
// The caller has passed the gained children through holdGained, which
// refuses the Land over a hidden child and dequeues one at zero, so no
// up waits on a hidden block, which the flip does not wait for, and the
// free takes no child before its up nets. The block itself is stored and
// not parked, as classifyPuts sorts a stored put, so its list holds: a
// parked block's put takes the repark path instead.
func (l *lander) logGained(ctx context.Context, key, old, union []byte) error {
	switch {
	case !l.logs:
	case !l.adopting && l.rec.recount:
		return l.rec.noteRewrite(ctx, l.state)
	case !l.adopting:
		var err error
		if l.up, err = appendGained(l.up, old, union); err != nil {
			return err
		}
	default:
		gained, err := appendGained(nil, old, union)
		if err != nil {
			return err
		}
		l.up = l.appendLogged(l.up, key, gained)
	}
	return nil
}

// holdGained checks the holds a stored block's list gains when it grows from
// the encoded list old to union, as holdChildren checks a born block's
// children outside the batch: a hidden child refuses the Land with an
// AbsentError, an unverified one joins the front while Open, and on a Volume
// that keeps the logs a listed child leaves the free queue and one stored
// without a list refuses the Land with block.ErrRefsUnknown, since no list
// would hold its own children. A child the batch gives birth to is stored by
// this Land with its list. It reads the gained children's lists in one batch,
// the listed ones' counts in one more, and the bytes of those without a list
// in a third. absent is the policy the entry's writer declared
// (lander.entryAbsent), which format 13 reads.
func (l *lander) holdGained(ctx context.Context, parentKey, old, union []byte, absent AbsentPolicy) error {
	// Format 13 routes gained edges through holdEdges.
	if l.rec.HeldFormat() {
		return l.holdGainedHeld(ctx, parentKey, old, union, nil, absent)
	}

	// Gather the gained children the batch does not give birth to.
	gained, err := appendGained(nil, old, union)
	if err != nil {
		return err
	}
	var refs []*block.BlockRef
	var keys [][]byte
	for _, key := range gained {
		if _, ok := l.born[string(key)]; ok {
			continue
		}
		ref, _, err := ParseBlockKey(key)
		if err != nil {
			return err
		}
		refs, keys = append(refs, ref), append(keys, key)
	}
	if len(refs) == 0 {
		return nil
	}

	// Pass each the settle's check, take the listed ones at zero off the
	// queue, and require the unlisted ones absent. The batch's own count
	// reads cover only its entries and their children, not a stored list's
	// gains, so the gained children's counts are read here.
	listed, err := l.holdOutside(ctx, refs, keys)
	if err != nil || !l.logs {
		return err
	}
	var held [][]byte
	for i, ok := range listed {
		if ok {
			held = append(held, keys[i])
		}
	}
	if _, err := l.rec.dequeueZeros(ctx, held, false); err != nil {
		return err
	}
	return l.requireListed(ctx, refs, listed)
}

// holdChildren counts the holder each born block gives each child: an
// implied holder of a child the batch stores too, and an up for any other.
// It reads the lists of the other children in one batch, and, on a Volume
// that keeps the logs, whether the store holds the bytes of those without a
// list in one more.
func (l *lander) holdChildren(ctx context.Context) error {
	// Format 13 routes every born block's walk and held-only children through
	// Records.holdEdges so Missing, Foreign, peer-held, pending, and hole
	// namers share one state table.
	if l.rec.HeldFormat() {
		return l.holdChildrenHeld(ctx)
	}

	// Give each child the batch stores its batch holder, and gather each
	// naming of the others: each gains its child a holder, one up, when the
	// Volume keeps the logs. A child two blocks reference is read twice in
	// the batch, which costs less than a map to find it. The keys share one
	// buffer: a born child's key is dropped from it.
	n, size := 0, 0
	for _, b := range l.order {
		n += len(b.children)
		for _, child := range b.children {
			size += blockKeyLen(child)
		}
	}
	outside := make([]*block.BlockRef, 0, n)
	keys := make([][]byte, 0, n)
	buf := make([]byte, 0, size)
	for _, b := range l.order {
		for _, child := range b.children {
			start := len(buf)
			buf = AppendBlockKey(buf, child)
			key := buf[start:len(buf):len(buf)]
			if c, ok := l.born[string(key)]; ok {
				c.holders++
				buf = buf[:start]
				continue
			}
			outside, keys = append(outside, child), append(keys, key)
		}
	}
	if l.logs {
		l.up = append(l.up, keys...)
	}
	if len(outside) == 0 {
		return nil
	}

	// Pass each the settle's check, dequeue the listed ones, and require the
	// unlisted ones absent.
	listed, err := l.holdOutside(ctx, outside, keys)
	if err != nil || !l.logs {
		return err
	}
	for i, ok := range listed {
		if ok {
			if err := l.dequeue(ctx, keys[i]); err != nil {
				return err
			}
		}
	}
	return l.requireListed(ctx, outside, listed)
}

// entryAbsent returns the policy entry's writer declares for its absent
// format 13 walk children: held by peers when the entry sets
// block.PutBatchEntry.PeerHeld and PutHold.IgnorePeerHeld does not turn the
// declaration off, and PutHold.DefaultAbsent otherwise.
//
// Invariant: a child held by peers leaves the front unchanged, so the
// collector may flip and free a stored block that only such a child's list
// would hold. That loses nothing a writer still needs only while every
// writer that declares it stores each child it wrote itself before, or in
// the same batch as, the entry (AbsentPolicy.tla).
func (l *lander) entryAbsent(entry *block.PutBatchEntry) AbsentPolicy {
	if entry.PeerHeld && !l.ignorePeer {
		return AbsentPeer
	}
	return l.defaultAbsent
}

// absentPolicy returns the format 13 absent-walk-child policy for an entry
// whose writer declared absent: held by peers for a fill or a copied entry,
// which write no child of their own, and absent otherwise.
func (l *lander) absentPolicy(copied bool, absent AbsentPolicy) AbsentPolicy {
	if l.partial || copied {
		return AbsentPeer
	}
	return absent
}

// holdGainedHeld routes the walk and held-only children gained by parentKey
// through Records.holdEdges on a format 13 store, under the policy absent the
// entry's writer declared.
func (l *lander) holdGainedHeld(ctx context.Context, parentKey, old, walkUnion, heldOnly []byte, absent AbsentPolicy) error {
	// Collect gained walk children and gained held-only children.
	gainedWalk, err := appendGained(nil, old, walkUnion)
	if err != nil {
		return err
	}
	var gainedHeld [][]byte
	if len(heldOnly) != 0 {
		heldUnion, err := unionChildren(old, heldOnly)
		if err != nil {
			return err
		}
		if gainedHeld, err = appendGained(nil, old, heldUnion); err != nil {
			return err
		}
	}
	if len(gainedWalk) == 0 && len(gainedHeld) == 0 {
		return nil
	}

	// Build intents for external gained children.
	batchSet := make(map[string]struct{}, len(l.born))
	for k := range l.born {
		batchSet[k] = struct{}{}
	}
	absentPolicy := l.absentPolicy(false, absent)
	edges := make([]EdgeIntent, 0, len(gainedWalk)+len(gainedHeld))
	for _, ck := range gainedWalk {
		if _, ok := l.born[string(ck)]; ok {
			continue
		}
		edges = append(edges, EdgeIntent{Key: ck, Absent: absentPolicy})
	}
	for _, ck := range gainedHeld {
		if _, ok := l.born[string(ck)]; ok {
			continue
		}
		edges = append(edges, EdgeIntent{Key: ck, HeldOnly: true})
	}
	if len(edges) == 0 {
		return nil
	}

	// Apply holdEdges and sync any Settled->Open reopen.
	_, missing, err := l.rec.holdEdges(ctx, l.blocks, l.state, parentKey, batchSet, edges)
	if err != nil {
		return err
	}
	if len(missing) != 0 {
		return &MissingChildrenError{Keys: missing}
	}
	if l.state.GetGeneration() != l.gen {
		l.gen = l.state.GetGeneration()
		l.dirty = true
	}
	return nil
}

// holdRefilledHeld routes a refilled hole's walk and held-only children
// through Records.holdEdges on a format 13 store and returns the external ups.
// absent is the policy the refilling entry's writer declared.
func (l *lander) holdRefilledHeld(ctx context.Context, parentKey []byte, children, held []*block.BlockRef, absent AbsentPolicy) ([][]byte, error) {
	// Skip when the refilled block has no children.
	if len(children) == 0 && len(held) == 0 {
		return nil, nil
	}

	// Build the batch set and absent policy.
	batchSet := make(map[string]struct{}, len(l.born))
	for k := range l.born {
		batchSet[k] = struct{}{}
	}
	absentPolicy := l.absentPolicy(false, absent)

	// Gather walk and deduplicated held-only edge intents.
	var walkSet map[string]struct{}
	if len(held) != 0 {
		walkSet = make(map[string]struct{}, len(children))
	}
	edges := make([]EdgeIntent, 0, len(children)+len(held))
	for _, child := range children {
		ck := BlockKey(child)
		if walkSet != nil {
			walkSet[string(ck)] = struct{}{}
		}
		if c, ok := l.born[string(ck)]; ok {
			c.holders++
			continue
		}
		edges = append(edges, EdgeIntent{Key: ck, Absent: absentPolicy})
	}
	for _, child := range held {
		ck := BlockKey(child)
		if _, dup := walkSet[string(ck)]; dup {
			continue
		}
		if c, ok := l.born[string(ck)]; ok {
			c.holders++
			continue
		}
		edges = append(edges, EdgeIntent{Key: ck, HeldOnly: true})
	}
	if len(edges) == 0 {
		return nil, nil
	}

	// Apply holdEdges and sync any Settled->Open reopen.
	ups, missing, err := l.rec.holdEdges(ctx, l.blocks, l.state, parentKey, batchSet, edges)
	if err != nil {
		return nil, err
	}
	if len(missing) != 0 {
		return nil, &MissingChildrenError{Keys: missing}
	}
	if l.state.GetGeneration() != l.gen {
		l.gen = l.state.GetGeneration()
		l.dirty = true
	}
	return ups, nil
}

// holdChildrenHeld applies Records.holdEdges to every born block's walk and
// held-only children on a format 13 store.
func (l *lander) holdChildrenHeld(ctx context.Context) error {
	// Build the set of blocks born in this batch.
	batchSet := make(map[string]struct{}, len(l.born))
	for k := range l.born {
		batchSet[k] = struct{}{}
	}

	// Evaluate each born block's edges through holdEdges.
	for _, b := range l.order {
		absentPolicy := l.absentPolicy(b.copied, b.absent)
		includeHeld := !b.copied && len(b.held) != 0
		if len(b.children) == 0 && !includeHeld {
			continue
		}
		var walkSet map[string]struct{}
		if includeHeld {
			walkSet = make(map[string]struct{}, len(b.children))
		}
		edges := make([]EdgeIntent, 0, len(b.children)+len(b.held))
		for _, child := range b.children {
			ck := BlockKey(child)
			if walkSet != nil {
				walkSet[string(ck)] = struct{}{}
			}
			if c, ok := l.born[string(ck)]; ok {
				c.holders++
				continue
			}
			edges = append(edges, EdgeIntent{Key: ck, Absent: absentPolicy})
		}
		if includeHeld {
			for _, child := range b.held {
				ck := BlockKey(child)
				if _, dup := walkSet[string(ck)]; dup {
					continue
				}
				if c, ok := l.born[string(ck)]; ok {
					c.holders++
					continue
				}
				edges = append(edges, EdgeIntent{Key: ck, HeldOnly: true})
			}
		}
		if len(edges) == 0 {
			continue
		}
		ups, missing, err := l.rec.holdEdges(ctx, l.blocks, l.state, BlockKey(b.ref), batchSet, edges)
		if err != nil {
			return err
		}
		if len(missing) != 0 {
			return &MissingChildrenError{Keys: missing}
		}
		if l.logs {
			l.up = append(l.up, ups...)
		}
		if l.state.GetGeneration() != l.gen {
			l.gen = l.state.GetGeneration()
			l.dirty = true
		}
	}
	return nil
}

// holdRefilled checks the holds a refilled hole gives children, its child list,
// as holdOutside checks a born block's: a child outside the batch that the
// generation hides refuses the Land with an AbsentError, so the writer puts it
// again. The hole's holder is one the child's count lacked, so the free may
// have parked the child while Open, and the flip unmarks a parked block before
// the up this Land logs can net. A child the flip left unmarked is the sweep's.
// A child the batch gives birth to is stored by this Land. A Settled Volume
// hides nothing and a partial Land counts a hidden child as an absent one, as
// PutHold.Partial describes, so holdRefilled reads nothing. Otherwise
// holdRefilled reads the children's lists in one batch.
func (l *lander) holdRefilled(ctx context.Context, children []*block.BlockRef) error {
	// Nothing is hidden while Settled, and a partial Land refuses no hidden
	// child.
	if l.partial || l.gen == Generation_GENERATION_SETTLED {
		return nil
	}

	// Check the children the batch does not give birth to.
	outside := make([]*block.BlockRef, 0, len(children))
	keys := make([][]byte, 0, len(children))
	for _, child := range children {
		key := BlockKey(child)
		if _, ok := l.born[string(key)]; !ok {
			outside, keys = append(outside, child), append(keys, key)
		}
	}
	if len(outside) == 0 {
		return nil
	}
	_, err := l.holdOutside(ctx, outside, keys)
	return err
}

// holdOutside checks the holds the born blocks give refs, children outside
// the batch whose block keys are keys, and reports whether the store lists
// each: one batched existence read while Settled, and otherwise one batched
// list read and holdStored's checks for each listed block.
func (l *lander) holdOutside(ctx context.Context, refs []*block.BlockRef, keys [][]byte) ([]bool, error) {
	// Read the lists in one batch.
	reads := make([][]byte, len(keys))
	for i, key := range keys {
		reads[i] = l.rec.key(kindChildren, key)
	}
	if l.gen == Generation_GENERATION_SETTLED {
		return kvtx.ExistsBatch(ctx, l.rec.tx, reads)
	}
	values, listed, err := kvtx.GetBatch(ctx, l.rec.tx, reads)
	if err != nil {
		return nil, err
	}

	// Pass each listed block the settle's check.
	for i, ok := range listed {
		if !ok {
			continue
		}
		if err := l.holdListed(ctx, refs[i], keys[i], listMarked(values[i]), !l.partial); err != nil {
			return nil, err
		}
	}
	return listed, nil
}

// holdStored checks a hold onto ref, a block the batch does not store, and
// reports whether the store lists it, as holdListed checks it. While Settled
// it reads only whether the list exists.
func (l *lander) holdStored(ctx context.Context, ref *block.BlockRef) (bool, error) {
	// Read the list, and while Settled no more.
	key := BlockKey(ref)
	if l.gen == Generation_GENERATION_SETTLED {
		return l.rec.HasChildren(ctx, ref)
	}
	listed, marked, err := l.rec.listState(ctx, key)
	if err != nil || !listed {
		return listed, err
	}
	return true, l.holdListed(ctx, ref, key, marked, true)
}

// holdListed checks a hold onto ref, a listed block at key the batch does not
// store, while the generation is not Settled: when refuseHidden is set it
// refuses a hidden one with an AbsentError, as Records.Hidden describes, and
// while Open it pushes an unverified one onto the front.
func (l *lander) holdListed(ctx context.Context, ref *block.BlockRef, key []byte, marked, refuseHidden bool) error {
	// Refuse a hidden block. A marked block may die and park, and the flip
	// unmarks a parked one.
	if refuseHidden {
		hidden, err := l.rec.Hidden(ctx, ref)
		if err != nil {
			return err
		}
		if hidden {
			return &AbsentError{Ref: ref}
		}
	}

	// Push an unverified block while Open.
	if marked || l.gen != Generation_GENERATION_OPEN {
		return nil
	}
	return l.rec.addFront(ctx, key)
}

// requireListed refuses the first of refs listed reports without a child list
// whose bytes the store holds: the children it references would hold nothing. A
// block the store lacks, such as a child stored after its parent, passes. Its
// holders count from its birth. It reads the unlisted blocks' bytes in one
// batch, and nothing when every one is listed.
func (l *lander) requireListed(ctx context.Context, refs []*block.BlockRef, listed []bool) error {
	// Gather the unlisted blocks, and read their bytes in one batch.
	var unlisted []*block.BlockRef
	for i, ok := range listed {
		if !ok {
			unlisted = append(unlisted, refs[i])
		}
	}
	if len(unlisted) == 0 {
		return nil
	}
	found, err := l.blocks.GetBlockExistsBatch(ctx, unlisted)
	if err != nil {
		return err
	}
	for i, ok := range found {
		if ok {
			return errors.Wrap(block.ErrRefsUnknown, unlisted[i].MarshalString())
		}
	}
	return nil
}

// readAttestGate reports whether move may land a root attested, reading its
// gate only when one of its roots asks to be.
func readAttestGate(ctx context.Context, move BucketRoots) (bool, error) {
	// Skip the read for a move that attests nothing.
	if move.AttestSettled == nil || !slices.ContainsFunc(move.Roots, block.NamedRoot.Attested) {
		return false, nil
	}
	return move.AttestSettled(ctx)
}

// moveRoot moves one named root from held to root.Ref, counting the holder it
// adds and the one it removes. wasAttested reports that the name was attested
// on held, so it held nothing there and moving off it removes no holder.
// attestable reports that the move's attest gate was settled.
func (l *lander) moveRoot(ctx context.Context, bucketID string, root block.NamedRoot, held *block.BlockRef, wasAttested, attestable bool) error {
	// A root that keeps its block changes no holder and only moves its
	// lease, keeping its kind.
	entry := heldRootEntry(BlockKey(root.Ref), root.Lease)
	if root.Ref.GetEmpty() {
		entry.Lease = ""
	}
	if !root.Ref.GetEmpty() && SameRef(root.Ref, held) {
		if wasAttested {
			entry.Target = &RootEntry_Attested{Attested: BlockKey(root.Ref)}
		}
		return l.rec.SetRoot(ctx, bucketID, root.Name, entry)
	}

	// Note the block the name held when a running adoption began, none for
	// an attested name.
	if l.adopting {
		noted := held
		if wasAttested {
			noted = nil
		}
		if err := l.rec.NoteAdoptRoot(ctx, bucketID, root.Name, noted); err != nil {
			return err
		}
	}

	// Count the holder the root adds to its new block, or attest it.
	if !root.Ref.GetEmpty() {
		attest, err := l.holdRoot(ctx, root, attestable)
		if err != nil {
			return err
		}
		if attest {
			entry.Target = &RootEntry_Attested{Attested: BlockKey(root.Ref)}
		}
	}

	// Count the holder it takes from its old block, which an attested name
	// never gave.
	if !held.GetEmpty() && !wasAttested && l.logs {
		l.down = append(l.down, BlockKey(held))
	}

	// Write or free the name.
	if root.Ref.GetEmpty() {
		return l.rec.DeleteRoot(ctx, bucketID, root.Name)
	}
	return l.rec.SetRoot(ctx, bucketID, root.Name, entry)
}

// holdRoot counts the holder a root adds to the block it moves onto, which
// must be stored or born in the batch, and returns false. A root the writer
// marked attested onto a block the store lacks gains no holder instead, and
// holdRoot returns true: the store layered below holds the block, as
// block.NamedRoot.Attested describes, and the collector reads the name as
// free. It does so only when attestable reports the move's attest gate
// settled, and refuses the root as missing otherwise.
func (l *lander) holdRoot(ctx context.Context, root block.NamedRoot, attestable bool) (bool, error) {
	// A block the batch stores takes the root as a batch holder.
	if b, ok := l.born[string(BlockKey(root.Ref))]; ok {
		b.holders++
		return false, nil
	}

	// A stored block gains a holder.
	listed, err := l.holdStored(ctx, root.Ref)
	if err != nil {
		return false, err
	}
	if listed {
		if l.logs {
			key := BlockKey(root.Ref)
			l.up = append(l.up, key)
			return false, l.dequeue(ctx, key)
		}
		return false, nil
	}

	// A block stored without a child list may be referenced only while the
	// Volume keeps no logs. A block the store lacks may be referenced only by
	// an attested root.
	found, err := l.blocks.GetBlockExists(ctx, root.Ref)
	if err != nil {
		return false, err
	}
	switch {
	case !found && root.Attested() && attestable:
		return true, nil
	case !found:
		return false, errors.Wrapf(block.NotFoundError(root.Ref), "named root %q", root.Name)
	case l.logs:
		return false, errors.Wrapf(block.ErrRefsUnknown, "named root %q on %s", root.Name, root.Ref.MarshalString())
	}
	return false, nil
}

// requireMoveHeld requires held, as move.Mode says, the tree each root of
// move reaches that requires its blocks held and moves onto a new block. held
// are the blocks the roots held before.
func (l *lander) requireMoveHeld(ctx context.Context, move BucketRoots, held []*block.BlockRef) error {
	// Off checks nothing.
	if move.Mode == HeldOff {
		return nil
	}

	// Walk each strict root that moves onto a new block, refusing the first
	// block not held, or counting each one while observing, until a read
	// fails.
	var counts [NotHeldPut + 1]uint64
	notHeld := func(reason NotHeldReason, ref *block.BlockRef) error {
		if move.Mode == HeldEnforce {
			return errors.Wrap(block.ErrRootNotHeld, ref.MarshalString())
		}
		counts[reason]++
		return nil
	}
	var err error
	for i, root := range move.Roots {
		if root.RequireHeld && !root.Ref.GetEmpty() && !SameRef(root.Ref, held[i]) {
			if err = l.requireTree(ctx, root.Ref, move.StageHeld, notHeld); err != nil {
				break
			}
		}
	}

	// Enforcing refuses on the error. Observing lands as with the check off,
	// and reports what it counted, or only the error that stopped it.
	if move.Mode == HeldEnforce {
		return err
	}
	if err != nil {
		counts = [NotHeldPut + 1]uint64{}
	}
	if move.Observed != nil && (err != nil || counts != [NotHeldPut + 1]uint64{}) {
		move.Observed(counts, err)
	}
	return nil
}

// requireTree requires the tree a strict root on ref reaches held, as far as
// the batch carries it, and passes each block that is not to notHeld. A
// root on a block the batch does not store requires that block held. From a
// block the batch stores, born or put again, the walk visits each child: a
// child the batch stores is walked the same way, and any other, a boundary
// child, must be held. A block is held when the records hold it, or staged
// reports that an open stage does.
//
// Invariants. The check keeps an accepted root from naming a block the
// collector freed:
//
//  1. It reads Records.Held, never GetHolders: GetHolders reports one holder
//     for a block with no count record, missing ones included. Held refuses a
//     missing block, one without a child list, and one at zero holders on the
//     free queue. A block an earlier Land held at zero reads Held from that
//     Land's commit, since that Land took it off the queue and its up holds it
//     until the netting counts it, as lander.dequeue describes. A
//     stored block at zero still holds its children until it is freed, so a
//     boundary child under it reads Held; once the collector frees the
//     block, and then its children, none has a list and the move is
//     refused. A block with a list and no count record carries its
//     implied holder: netting writes a zero record whenever a block reaches
//     zero, and a free deletes both the list and the record, so neither
//     reads Held. A Volume never adopted, such as one of format 7 or 8 whose
//     collector does not free, nets nothing and has no zero records: there
//     the check refuses only a missing block or one with no list.
//  2. A held block holds its whole tree only by Collector invariant 1: a
//     block with no holders holds nothing. The walk stops at a held block,
//     so it does not cover a block another hold revived from Dead over a
//     child the collector freed before the revival: that block reads Held.
//     Held at the boundary is trusted, and every hold that does not require
//     its blocks held can break that trust: any root move without
//     RequireHeld, a stage root, or a put of a block naming the Dead block as
//     a child can land on a stored Dead block whose child was freed, which
//     happens only with frees on. Today only a Space's admit, moving its
//     payloads root, sets RequireHeld; every other hold is of this kind, such
//     as replay's payload moves, the payload reset and the World head move.
//  3. A put proves the block's own bytes, never its children: a block the
//     batch stores, born or put again, may have been Dead with its children
//     freed. So the requirement follows the batch down to its boundary, and
//     the walk reads nothing for a block the batch stores. It walks the
//     entries' refs as their children, which only RefsKnown proves, so a
//     block the batch stores only through a copied entry is not held: its
//     refs prove nothing of its children, and its stored list may be one
//     the settle has yet to check. The admit's batch holds only its
//     HeldRoots block, encoded from content with RefsKnown. A boundary
//     block at zero on the free queue reads not Held; an open stage then
//     proves it, as
//     every stage put lands a block's children before the block, with its
//     stage roots, so a block a stage root holds is stored whole. Any open
//     stage of the process is proof, not only the writer's. staged reads the
//     stage's root in this transaction, and a stage released before it holds
//     nothing. The stage is proof only at the instant of this Land; from it
//     on the move's own holders keep the block, so a later release of the
//     stage changes nothing. A stage holds a block only while it is a stage
//     root: a later batch of the stage that names it as a child releases
//     that root, so an interior block of a staged tree at netted zero is
//     refused unless its own stage root remains.
//  4. A root that keeps its block checks nothing: the name holds the block.
//  5. Observing never fails the Land: the check only reads, and a check that
//     errors or is cancelled counts nothing, and the Land proceeds as with the
//     check off. Only HeldEnforce returns the error.
//
// Cost: nothing for a block the batch stores; one child list and one count
// record read for each distinct boundary block, and staged's reads for one
// not held.
func (l *lander) requireTree(ctx context.Context, ref *block.BlockRef, staged stageHeld, notHeld func(NotHeldReason, *block.BlockRef) error) error {
	// A root the batch does not store must be held itself, and one it stores
	// through a copied entry is not.
	switch _, c := l.carried(ref); c {
	case carryNone:
		return l.requireHeld(ctx, ref, staged, NotHeldRoot, notHeld)
	case carryCopied:
		return notHeld(NotHeldRoot, ref)
	case carryKnown:
		// The batch stores the root, so its children are the boundary.
	}

	// Walk the blocks the batch stores from content, requiring each boundary
	// child held.
	walk := []*block.BlockRef{ref}
	seen := map[string]struct{}{string(BlockKey(ref)): {}}
	for len(walk) != 0 {
		children, _ := l.carried(walk[len(walk)-1])
		walk = walk[:len(walk)-1]
		for _, child := range children {
			if child.GetEmpty() {
				continue
			}
			key := string(BlockKey(child))
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			var err error
			switch _, c := l.carried(child); c {
			case carryKnown:
				walk = append(walk, child)
			case carryCopied:
				err = notHeld(NotHeldChild, child)
			default:
				err = l.requireHeld(ctx, child, staged, NotHeldChild, notHeld)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// carry is how a batch stores a block, as the held check reads it.
type carry uint8

const (
	// carryNone is a block the batch does not store, or a copied put of a
	// parked block, which keeps its stored list.
	carryNone carry = iota
	// carryKnown is a block the batch stores, born or put again, through an
	// entry whose refs it read from content.
	carryKnown
	// carryCopied is a block the batch stores through a copied entry, whose
	// refs prove nothing of its children.
	carryCopied
)

// carried returns how the batch stores ref, and its children when it stores
// it from content.
func (l *lander) carried(ref *block.BlockRef) ([]*block.BlockRef, carry) {
	// A born block carries its list unless the put keeps the stored one or
	// copied it.
	key := BlockKey(ref)
	if b, ok := l.born[string(key)]; ok {
		switch {
		case b.keep:
			return nil, carryNone
		case b.copied:
			return nil, carryCopied
		}
		return b.children, carryKnown
	}

	// A block put again carries the refs of its last entry, if known.
	entry, ok := l.touched[string(key)]
	switch {
	case !ok:
		return nil, carryNone
	case !entry.RefsKnown:
		return nil, carryCopied
	}
	return entry.Refs, carryKnown
}

// requireHeld passes ref to notHeld for reason unless the records hold it or
// staged reports that an open stage does.
func (l *lander) requireHeld(ctx context.Context, ref *block.BlockRef, staged stageHeld, reason NotHeldReason, notHeld func(NotHeldReason, *block.BlockRef) error) error {
	held, err := l.rec.Held(ctx, ref)
	if err != nil || held {
		return err
	}
	if staged != nil {
		if held, err = staged(ctx, ref); err != nil || held {
			return err
		}
	}
	return notHeld(reason, ref)
}

// appendLogs holds each born block beyond its implied holder and each block
// put again, dequeues the stored blocks the Land holds, and appends the ups
// and downs, on a Volume that keeps the logs.
func (l *lander) appendLogs(ctx context.Context, now time.Time) error {
	// Without the logs there is nothing to append.
	if !l.logs {
		return nil
	}

	// Count each born block's holders beyond its implied one. A block whose
	// bytes were stored without a child list may have holders the store
	// cannot see, so it keeps one more and never frees on a guess. A block
	// the batch gives no holder takes its implied one back with a down, so
	// an unheld put is garbage once the down ages past the grace period,
	// unless a parent or a root holds it first.
	for _, b := range l.order {
		extra := b.holders - 1
		if b.reput {
			extra++
		}
		for range max(extra, 0) {
			l.up = append(l.up, BlockKey(b.ref))
		}
		if extra < 0 {
			l.down = append(l.down, BlockKey(b.ref))
		}
	}

	// Hold each block put again as a born put is held: an up now, which
	// dequeues it, and a down for the same holder one grace period on.
	for _, key := range slices.Sorted(maps.Keys(l.touched)) {
		l.up = append(l.up, []byte(key))
		l.down = append(l.down, []byte(key))
		if err := l.dequeue(ctx, []byte(key)); err != nil {
			return err
		}
	}

	// Append the logs, which change the state only in the state layout.
	if len(l.up) == 0 && len(l.down) == 0 {
		return nil
	}
	l.dirty = l.dirty || !l.state.GetLogHeads()
	return l.rec.appendLogs(ctx, l.state, now, l.up, l.down)
}

// dequeue deletes the queue entry of key, a stored block the Land holds,
// when classifyPuts read its count at zero. Each such block also has an up
// in this Land, which lifts its count once it nets, so the block leaves the
// queue for the window between the hold and its net, when its count still
// reads zero. A block at zero keeps its queue entry at the ripe sequence its
// zero record holds, so the count read finds the entry without a queue scan.
// Nothing the Land writes before it changes such a block's count, so the
// read stays current.
//
// Cost: one delete per block at zero, and no read.
func (l *lander) dequeue(ctx context.Context, key []byte) error {
	// A block read at zero leaves the queue once.
	ripe, ok := l.holds.zeros[string(key)]
	if !ok {
		return nil
	}
	delete(l.holds.zeros, string(key))
	return l.rec.tx.Delete(ctx, l.rec.queueKey(ripe, key))
}

// SameRef reports whether a and b reference the same block, or are both empty.
func SameRef(a, b *block.BlockRef) bool {
	if a.GetEmpty() || b.GetEmpty() {
		return a.GetEmpty() == b.GetEmpty()
	}
	return a.EqualsRef(b)
}
