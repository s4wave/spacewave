package kvtx

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/volume"
)

// openStage is the in-process state of one stage.
type openStage struct {
	// released records that the stage's release was called. The next
	// changing direct transaction releases its roots.
	released bool
	// drained is the name of the last root a committed transaction released
	// of the released stage, where the next slice resumes, guarded by
	// rootPinMu.
	drained string
	// mu guards roots and moving, apart from rootPinMu, so a staged batch's
	// lookups never hold the lock every changing transaction takes. It is
	// taken after rootPinMu, never before.
	mu sync.Mutex
	// roots are the roots the stage's committed transactions hold, by name.
	// Renewal holds a root again from here when a collector released it for
	// a lapsed lease while the stage was open, and a put releases a root it
	// references with this record's block as the root's Previous.
	roots map[string]*block.BlockRef
	// moving maps each root name a transaction of the stage may move now to
	// a channel that closes once that transaction settled its moves into
	// roots, as reserveStage describes.
	moving map[string]chan struct{}
	// lost records that a root the stage held is gone with its block: its
	// process stalled past the lease and the grace period, so the stage can
	// no longer build on what it wrote.
	lost bool
}

// errStageLost rejects a write through a stage that lost a root it held.
var errStageLost = errors.Wrap(block.ErrStageReleased, "stage lost a root it held while its process stalled past the lease and grace period")

// stageNames are the root names a staged batch touches, each encoded once
// and outside any lock.
type stageNames struct {
	// put records the root that holds each entry.
	put map[string]*block.BlockRef
	// named records the roots on the blocks the entries reference.
	named map[string]struct{}
}

// newStageNames records the roots of entries and of the blocks they reference.
func newStageNames(stage string, entries []*block.PutBatchEntry) stageNames {
	n := stageNames{put: make(map[string]*block.BlockRef), named: make(map[string]struct{})}
	for _, entry := range entries {
		if entry == nil || entry.Tombstone || len(entry.Data) == 0 {
			continue
		}
		n.put[refRootName(stage, entry.Ref)] = entry.Ref
		for _, child := range entry.Refs {
			n.named[refRootName(stage, child)] = struct{}{}
		}
	}
	return n
}

// stageMove is one transaction's reservation of the stage root names it may
// move, from before it reads the stage's record until it settles its moves.
type stageMove struct {
	// st is the stage.
	st *openStage
	// names are the reserved root names.
	names []string
	// done closes when the transaction settled.
	done chan struct{}
	// held are the roots the stage's record holds among names, read under
	// the reservation.
	held map[string]*block.BlockRef
}

// reserveStage reserves names on the open stage for one transaction and
// reads the roots the stage's record holds among them, only those, not every
// root the stage holds, under the stage's own lock. It refuses as useStage
// does unless the stage is open, so a release or a loss that comes between a
// batch's slices refuses the next one. The caller settles the reservation.
//
// Invariant: at most one transaction of a stage moves a given stage root at a
// time, and its record of that root is settled before the next one reads it.
// A transaction that needs a name another transaction of the same stage holds
// waits, without any lock, until that one settles, then reads the record
// again: a root the other committed a release of is no longer in the record,
// so the waiter neither releases it again nor finds it moved. Two overlapping
// batches of one stage, such as two spilled puts over one kept block, or one
// overlapping the kept block's own store, therefore never move one root
// against each other. Whatever moved a reserved root while the stage held the
// reservation is outside the stage, such as the collector releasing a lapsed
// lease's root: the Previous check refuses that move with ErrRootMoved, and
// the stage is lost, as before. A transaction reserves every name or reserves
// none before it waits, so two reservations never wait on each other.
func (v *Volume) reserveStage(ctx context.Context, stage string, names []string) (*stageMove, error) {
	for {
		// Require the open stage.
		st, err := v.useStage(ctx, stage)
		if err != nil {
			return nil, err
		}

		// Reserve every name, or wait for the transaction that holds one.
		m, wait := st.reserve(names)
		if m != nil {
			return m, nil
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-wait:
		}
	}
}

// reserve reserves names for one transaction and reads the roots the
// stage's record holds among them, or returns the channel of a transaction
// that holds one of them and reserves none.
func (st *openStage) reserve(names []string) (*stageMove, chan struct{}) {
	// Find a name another transaction holds.
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, name := range names {
		if wait, ok := st.moving[name]; ok {
			return nil, wait
		}
	}

	// Reserve them all under one channel and read the record's roots.
	m := &stageMove{st: st, names: names, done: make(chan struct{}), held: make(map[string]*block.BlockRef)}
	if st.moving == nil {
		st.moving = make(map[string]chan struct{})
	}
	for _, name := range names {
		st.moving[name] = m.done
		if root, ok := st.roots[name]; ok {
			m.held[name] = root
		}
	}
	return m, nil
}

// settle records the moves the transaction committed, none unless it
// committed, then frees its names and wakes the transactions waiting on them.
func (m *stageMove) settle(moves []block.NamedRoot) {
	// Apply the moves to the record and free the names under the stage's
	// lock, so a waiter reads the settled record.
	m.st.mu.Lock()
	defer m.st.mu.Unlock()
	m.st.note(moves)
	for _, name := range m.names {
		delete(m.st.moving, name)
	}
	close(m.done)
}

// names returns the root names of the entries and the blocks they reference.
func (n stageNames) names() []string {
	// Take each entry's name, then each referenced name no entry has.
	out := make([]string, 0, len(n.put)+len(n.named))
	for name := range n.put {
		out = append(out, name)
	}
	for name := range n.named {
		if _, ok := n.put[name]; !ok {
			out = append(out, name)
		}
	}
	return out
}

// loseStage marks a stage lost, so every later write through it fails.
func (v *Volume) loseStage(stage string) {
	unlock, _ := v.rootPinMu.Lock(context.Background())
	defer unlock()
	if st := v.stages[stage]; st != nil {
		st.lost = true
	}
}

// note applies the root moves a committed transaction of the stage made to
// its record, under the stage's lock.
func (st *openStage) note(moves []block.NamedRoot) {
	for _, move := range moves {
		if move.Ref.GetEmpty() {
			delete(st.roots, move.Name)
			continue
		}
		if st.roots == nil {
			st.roots = make(map[string]*block.BlockRef)
		}
		st.roots[move.Name] = move.Ref
	}
}

// OpenStage opens a stage of this process and returns its name. A stage holds
// each block written through it under a leased root of its own, from the put
// that stores the block until a block written through it references the
// block, or until the stage releases it. The first stage of a process starts
// the process lease, one transaction, so the stage's first batch lands in one
// transaction. A later stage that writes nothing costs no transaction. The
// release leaves the stage's roots for the next changing direct transaction
// to release, like a reader pin. Closing the Volume releases its open stages,
// and the collector releases the roots of a process that died once their
// lease lapses.
func (v *Volume) OpenStage(ctx context.Context) (string, func(), error) {
	// Refuse new stages after the Volume closes.
	unlock, err := v.rootPinMu.Lock(ctx)
	if err != nil {
		return "", nil, err
	}
	if v.rootPinsClosed {
		unlock()
		return "", nil, volume.ErrVolumeClosed
	}

	// Register the stage.
	stage := stageRootPrefix + v.procID + "/" + ulid.NewULID()
	v.stages[stage] = &openStage{}
	unlock()

	// Start the process lease if this process has none yet.
	if id, seen := v.processLease(); id == "" {
		if err := v.renewShort(ctx, seen); err != nil {
			v.releaseStage(stage)
			return "", nil, err
		}
	}
	return stage, func() { v.releaseStage(stage) }, nil
}

// releaseStage marks a stage released, for the next changing direct
// transaction to release its roots.
func (v *Volume) releaseStage(stage string) {
	unlock, _ := v.rootPinMu.Lock(context.Background())
	defer unlock()
	if st := v.stages[stage]; st != nil && !st.released {
		st.released = true
		v.releasedStages = append(v.releasedStages, stage)
		v.wakeStageDrain()
	}
}

// useStage returns the open stage, or block.ErrStageReleased unless it is
// open: a released stage's roots would hold blocks nothing reaches, and a lost
// one's writes would reference blocks the collector freed.
func (v *Volume) useStage(ctx context.Context, stage string) (*openStage, error) {
	// Read the stage under the pin lock.
	unlock, err := v.rootPinMu.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	st := v.stages[stage]
	switch {
	case st == nil || st.released:
		return nil, block.ErrStageReleased
	case st.lost:
		return nil, errStageLost
	}
	return st, nil
}

// errStageSliceFull ends the list of a stage's roots at the slice's limit.
var errStageSliceFull = errors.New("stage slice full")

// listStageRoots returns a release of every root stage holds in p.
func listStageRoots(ctx context.Context, p *physicalTx, stage string) ([]block.NamedRoot, error) {
	releases, _, err := listStageRootsAfter(ctx, p, stage, "", 0)
	return releases, err
}

// listStageRootsAfter returns a release of the roots stage holds in p after
// the root named after, in name order, at most limit of them, or all with a
// zero limit. It seeks to after rather than walking the roots a committed
// slice released, so each slice costs its own roots. done reports that the
// list reached the stage's last root.
func listStageRootsAfter(ctx context.Context, p *physicalTx, stage, after string, limit int) ([]block.NamedRoot, bool, error) {
	// List the roots after the cursor, stopping at the limit.
	var releases []block.NamedRoot
	err := p.rec.ListRootsAfter(ctx, "", stage+"/", after, func(name string, entry *block_gc.RootEntry) error {
		// Stop at the limit once a root past it shows the list is not done.
		if limit != 0 && len(releases) == limit {
			return errStageSliceFull
		}
		ref, _, err := block_gc.ParseBlockKey(entry.TargetKey())
		if err != nil {
			return err
		}
		releases = append(releases, block.NamedRoot{Name: name, Previous: ref})
		return nil
	})

	// A list that stopped at the limit is not done.
	if errors.Is(err, errStageSliceFull) {
		return releases, false, nil
	}
	return releases, err == nil, err
}

// PrepareStagedBlock stores a block the open stage holds. It returns
// block.ErrStageReleased after the stage is released.
func (v *Volume) PrepareStagedBlock(ctx context.Context, stage string, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Build the block reference, then store the block under the stage.
	ctx = block.WithPutOpts(ctx, opts)
	putOpts, _ := block.PutOptsWithoutSync(opts)
	v.noteUnknownRefs(putStaged, data, putOpts)
	entry, err := putEntry(data, putOpts, v.GetHashType())
	if err != nil {
		return nil, false, err
	}
	existed, err := v.prepareStaged(ctx, stage, []*block.PutBatchEntry{entry})

	// Count the block it stored, or the refusal.
	if err == nil {
		v.countPut(putStaged, len(data), existed[0])
		return entry.Ref, existed[0], nil
	}
	v.countRefused(putStaged, err)
	return nil, false, err
}

// PrepareStagedBlockBatch stores a batch the open stage holds.
func (v *Volume) PrepareStagedBlockBatch(ctx context.Context, stage string, entries []*block.PutBatchEntry) ([]bool, error) {
	// An empty batch writes nothing.
	if len(entries) == 0 {
		return nil, nil
	}

	// Store the batch under the stage and count the blocks it stored, those
	// of the slices that landed before a refusal too, and the refusal.
	v.noteUnknownRefsBatch(putStaged, entries)
	existed, err := v.prepareStaged(ctx, stage, entries)
	v.countPutBatch(putStaged, entries[:len(existed)], existed)
	v.countRefused(putStaged, err)
	if err != nil {
		return nil, err
	}
	return existed, nil
}

// stageSliceEntries bounds one transaction of a staged batch along with
// stageSliceMin and stageSliceTarget.
const (
	// stageSliceEntries bounds the entries one transaction of a staged batch
	// lands.
	stageSliceEntries = 256
	// stageSliceMin is the fewest entries pacing cuts a slice to. A commit
	// has a fixed cost, an fsync on a durable store, that no smaller slice
	// removes: on a store whose commit alone exceeds stageSliceTarget, halving
	// past this floor would add commits without shortening a hold, and the
	// batch would land one entry per commit. slicePacer raises the floor of a
	// batch whose holds show a larger fixed cost.
	stageSliceMin = 16
	// stageSliceTarget is how long one transaction of a staged batch aims to
	// hold the store's writer, from its open to its commit. A slice that ran
	// longer halves the next one, down to stageSliceMin entries, and one that
	// ran under half of it doubles the next, up to stageSliceEntries.
	stageSliceTarget = 10 * time.Millisecond
)

// prepareStaged stores entries under the stage. The stage takes a root on
// each entry it does not hold yet and releases its root on each block an
// entry references, whose holder the entry now is: so a stage holds the tops of
// what it built, and a block written through it stays held from its put on.
//
// A batch lands in slices, consecutive transactions of at most stageSlice
// entries in batch order, so no transaction holds the store's writer for more
// than one slice. Each slice keeps the caller's class: a caller that marks
// ctx with block.WithBackground, as upkeep ahead of its adopting write does,
// queues each slice behind every waiting foreground writer, so the longest
// wait it adds to one is a slice's hold. A foreground caller's slices, such
// as a World write's as it builds its state, queue in arrival order among the
// foreground writers, so a writer already waiting goes before the next one. A
// store's readers never wait on a writer. A slice ends only where no entry
// in it references a block a later entry stores, so a batch that references
// later entries lands in fewer, longer slices, and one whose first entry
// references its last entry lands whole. With stageSlice zero, under
// Config.StageOneTransaction, the batch lands in one transaction.
//
// It returns the existence of the entries of the slices that landed, those
// before a refusal too, with the refusal.
//
// Invariants of the sliced landing:
//
//   - A block's children land before it, in the same transaction as the stage
//     roots that hold them, or in an earlier one: slices cut a batch only
//     between entries, in order, and only after an entry up to which no
//     entry references a block a later one stores (stageCuts). A child an
//     earlier slice landed stays held by its stage root until the slice that
//     lands its parent releases that root, so no collector pass between
//     slices can free the child (heldByStage relies on this hold).
//   - Each transaction moves only the stage roots of its own entries and of
//     the blocks they reference: its moves are computed from its slice alone,
//     after it finds the stage still open.
//   - A refusal or a cancellation partway leaves the earlier slices
//     committed, their blocks held by the stage's roots, and returns the
//     error. A retry of the batch finds those blocks held. The stage's
//     release, or its lease's expiry, lets the collector take what no parent
//     references.
func (v *Volume) prepareStaged(ctx context.Context, stage string, entries []*block.PutBatchEntry) ([]bool, error) {
	// Require an open stage, atomic publication and room above the disk
	// reserve; Land decides what a block without its child list does.
	if _, err := v.useStage(ctx, stage); err != nil {
		return nil, err
	}
	if !v.HoldsRoots() {
		return nil, block.ErrAtomicCommitUnsupported
	}
	if err := v.checkReserve(ctx, batchBytes(entries)); err != nil {
		return nil, err
	}

	// Name every entry, so the stage can name its roots.
	for _, entry := range entries {
		if entry != nil && !entry.Tombstone && entry.Ref.GetEmpty() {
			ref, err := block.BuildBlockRef(entry.Data, &block.PutOpts{HashType: v.GetHashType()})
			if err != nil {
				return nil, err
			}
			entry.Ref = ref
		}
	}

	// Land the batch whole, or in slices paced by their holds.
	if v.stageSlice == 0 || len(entries) <= v.stageSlice {
		existed, _, err := v.landStaged(ctx, stage, entries)
		return existed, err
	}
	cuts := stageCuts(entries)
	existed := make([]bool, 0, len(entries))
	pace := newSlicePacer(v.stageSlice)
	for s := 0; s != len(entries); {
		// Land the next slice, cut where no landed entry references a
		// later one.
		e := nextCut(cuts, s, min(s+pace.n, len(entries)))
		got, hold, err := v.landStaged(ctx, stage, entries[s:e])
		if err != nil {
			return existed, err
		}
		existed = append(existed, got...)
		pace.landed(e-s, hold)
		s = e
	}
	return existed, nil
}

// slicePacer sizes the slices of one staged batch by their holds of the
// store's writer.
//
// A slice that held longer than stageSliceTarget halves the next one, and one
// that held under half of it doubles the next, between floor and ceil. A hold
// is a fixed cost per transaction, such as the lease check, the stage read and
// the commit, plus a cost per entry, and only the second shrinks with the
// slice. When a smaller slice than the last held for more than three quarters
// of the last one's hold, the fixed cost is over twice the entries' own: so
// the pacer raises floor to the last slice's size for the rest of the batch.
// Smaller slices would add commits without shortening a hold, and each slice
// waits its turn behind every queued writer, so on a loaded store a batch
// paced down to the fewest entries would take one queue round per 16 entries.
type slicePacer struct {
	// n is the size of the next slice.
	n int
	// floor and ceil bound n.
	floor, ceil int
	// last and lastHold are the size and hold of the last slice landed.
	last     int
	lastHold time.Duration
}

// newSlicePacer returns a pacer whose first slice, and largest, is ceil
// entries.
func newSlicePacer(ceil int) *slicePacer {
	return &slicePacer{n: ceil, floor: min(stageSliceMin, ceil), ceil: ceil}
}

// landed records that a slice of k entries held the writer for hold, and sizes
// the next slice.
func (p *slicePacer) landed(k int, hold time.Duration) {
	// Stop halving where a smaller slice no longer shortens the hold.
	if p.last != 0 && k < p.last && hold > p.lastHold*3/4 {
		p.floor = min(max(p.floor, p.last), p.ceil)
	}
	p.last, p.lastHold = k, hold

	// Halve after a long hold and double after a short one.
	switch {
	case hold > stageSliceTarget:
		p.n = p.n / 2
	case hold < stageSliceTarget/2:
		p.n = p.n * 2
	}
	p.n = min(max(p.n, p.floor), p.ceil)
}

// stageCuts reports, for each i, whether entries may be cut after i: whether
// no entry up to i references a block that only a later entry stores. A slice
// that ends at such a cut holds each of its blocks' children itself, or finds
// them in an earlier slice. The last entry is always a cut.
func stageCuts(entries []*block.PutBatchEntry) []bool {
	// Index the first entry that stores each block by its block key.
	var key [1 + 64]byte
	at := make(map[string]int, len(entries))
	for i, entry := range entries {
		if entry == nil || entry.Tombstone || len(entry.Data) == 0 {
			continue
		}
		k := block_gc.AppendBlockKey(key[:0], entry.Ref)
		if _, ok := at[string(k)]; !ok {
			at[string(k)] = i
		}
	}

	// Carry the furthest entry referenced so far. A cut lies where that
	// entry is behind.
	cuts := make([]bool, len(entries))
	reach := 0
	for i, entry := range entries {
		if entry != nil && !entry.Tombstone {
			for _, child := range entry.Refs {
				if j, ok := at[string(block_gc.AppendBlockKey(key[:0], child))]; ok {
					reach = max(reach, j)
				}
			}
		}
		cuts[i] = reach <= i
	}
	return cuts
}

// nextCut returns the end of the slice that starts at s: the latest cut that
// keeps it to want, or past want the first cut, when none does.
func nextCut(cuts []bool, s, want int) int {
	for e := want; e > s; e-- {
		if cuts[e-1] {
			return e
		}
	}
	for e := want + 1; ; e++ {
		if cuts[e-1] {
			return e
		}
	}
}

// landStaged stores entries under the open stage and moves the stage's roots
// in one transaction, then records the moves; a background copied put waits
// out a sweep, as retrySwept describes. It returns how long the last
// transaction held the writer. A root the stage's record holds that the table
// no longer does refuses the put, and the stage is lost: the transaction
// reserved the root's name, so only a move from outside the stage, as
// reserveStage describes, can have taken it.
func (v *Volume) landStaged(ctx context.Context, stage string, entries []*block.PutBatchEntry) ([]bool, time.Duration, error) {
	var existed []bool
	var hold time.Duration
	err := v.retrySwept(ctx, func() error {
		var err error
		existed, hold, err = v.landStagedOnce(ctx, stage, entries)
		return err
	})
	return existed, hold, err
}

// landStagedOnce is one attempt of landStaged, reading the stage's roots
// again.
func (v *Volume) landStagedOnce(ctx context.Context, stage string, entries []*block.PutBatchEntry) ([]bool, time.Duration, error) {
	// Reserve the roots the batch moves and always settle the reservation.
	names := newStageNames(stage, entries)
	move, err := v.reserveStage(ctx, stage, names.names())
	if err != nil {
		return nil, 0, err
	}
	var settled []block.NamedRoot
	defer func() { move.settle(settled) }()

	// Land the entries with the moves that hold them under the process lease.
	var roots []block.NamedRoot
	var existed []bool
	var opened time.Time
	err = v.withProcessLease(ctx, func(p *physicalTx, lease string) error {
		// Refuse once the stage is released: its release queued the stage's
		// roots for slices that no root landed after may join, so a root
		// this transaction moved in would outlive them.
		if _, err := v.useStage(ctx, stage); err != nil {
			return err
		}

		// Land the entries, holding the stage's new roots under the lease.
		opened = time.Now()
		roots = stageMoves(names, move.held, lease)
		var err error
		existed, err = v.land(ctx, p, "", entries, roots)
		return err
	})

	// Measure the hold, then record the moves or lose the stage before the
	// deferred settle wakes waiters.
	var hold time.Duration
	if !opened.IsZero() {
		hold = time.Since(opened)
	}
	switch {
	case err == nil:
		settled = roots
	case isRootMoved(err):
		v.loseStage(stage)
		return nil, hold, errors.Wrap(errStageLost, err.Error())
	}
	return existed, hold, err
}

// stageMoves returns the root moves that hold each entry of a staged batch
// and release the stage's roots on the blocks the entries reference. held is
// the stage's record of its roots among names, read under the batch's
// reservation: a release carries the record's block as its Previous, so a
// root a collector took refuses the put rather than leaving the parent over a
// freed block.
func stageMoves(names stageNames, held map[string]*block.BlockRef, lease string) []block.NamedRoot {
	// Hold each entry the stage does not hold yet, unless another entry
	// references it.
	put, named := names.put, names.named
	var roots []block.NamedRoot
	for _, name := range slices.Sorted(maps.Keys(put)) {
		_, isNamed := named[name]
		if _, isHeld := held[name]; !isNamed && !isHeld {
			roots = append(roots, block.NamedRoot{Name: name, Ref: put[name], Lease: lease})
		}
	}

	// Release the stage's roots on the named blocks.
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if ref, isHeld := held[name]; isHeld {
			roots = append(roots, block.NamedRoot{Name: name, Previous: ref})
		}
	}
	return roots
}

// StageRoots returns the blocks the open stage's committed transactions hold,
// from its record, reading no storage. A released stage returns none; a lost
// stage returns block.ErrHeldUnknown so a fence answer fails safe.
func (v *Volume) StageRoots(ctx context.Context, stage string) ([]*block.BlockRef, error) {
	// Find the open stage.
	st, err := v.useStage(ctx, stage)
	if errors.Is(err, errStageLost) {
		return nil, block.ErrHeldUnknown
	}
	if errors.Is(err, block.ErrStageReleased) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Copy its roots under its lock.
	st.mu.Lock()
	defer st.mu.Unlock()
	return slices.Collect(maps.Values(st.roots)), nil
}

// ReleaseStageRoots releases the open stage's roots on refs in one
// transaction, once a parent written outside the stage holds them. The stage
// stays open. A released or lost stage's roots are released without a
// reservation, since no transaction of that stage moves them any more.
func (v *Volume) ReleaseStageRoots(ctx context.Context, stage string, refs []*block.BlockRef) error {
	// Reserve the roots on refs while the stage is open, so no transaction of
	// the stage moves them meanwhile.
	var names []string
	for _, ref := range refs {
		if !ref.GetEmpty() {
			names = append(names, refRootName(stage, ref))
		}
	}
	move, err := v.reserveStage(ctx, stage, names)
	if err != nil && !errors.Is(err, block.ErrStageReleased) {
		return err
	}
	var settled []block.NamedRoot
	if move != nil {
		defer func() { move.settle(settled) }()
	}

	// Release the stage roots the table holds on refs.
	var releases []block.NamedRoot
	err = v.withDirectAtomic(ctx, func(p *physicalTx) error {
		// Find the stage roots held on refs.
		releases = nil
		for _, ref := range refs {
			if ref.GetEmpty() {
				continue
			}
			name := refRootName(stage, ref)
			entry, err := p.rec.GetRoot(ctx, "", name)
			if err != nil {
				return err
			}
			if entry != nil {
				releases = append(releases, block.NamedRoot{Name: name, Previous: ref})
			}
		}

		// Release them.
		if len(releases) == 0 {
			return nil
		}
		_, err := v.land(ctx, p, "", nil, releases)
		return err
	})
	if err == nil {
		settled = releases
	}
	return err
}

// HoldStageCompleteRoots reports which roots have a completion proof, durable
// or pending, and holds each of them under the open stage in the same
// transaction. The collector frees a proof with its root, so a held root
// keeps the whole graph its proof covers until the stage releases the root.
func (v *Volume) HoldStageCompleteRoots(ctx context.Context, stage string, refs []*block.BlockRef) ([]bool, error) {
	// Reserve the roots on refs under the open stage.
	var names []string
	for _, ref := range refs {
		if !ref.GetEmpty() {
			names = append(names, refRootName(stage, ref))
		}
	}
	move, err := v.reserveStage(ctx, stage, names)
	if err != nil {
		return nil, err
	}
	var settled []block.NamedRoot
	defer func() { move.settle(settled) }()

	// Check the proofs and hold the proved roots in one transaction.
	complete := make([]bool, len(refs))
	var holds []block.NamedRoot
	err = v.withProcessLease(ctx, func(p *physicalTx, lease string) error {
		// Refuse once the stage is released, as landStagedOnce does, so no
		// root lands behind the cursor of the stage's release.
		if _, err := v.useStage(ctx, stage); err != nil {
			return err
		}

		// Hold each root whose proof is recorded or pending.
		holds = nil
		clear(complete)
		for i, ref := range refs {
			if ref.GetEmpty() {
				continue
			}
			ok, err := v.rootCompleteTx(ctx, p, ref)
			if err != nil || !ok {
				if err != nil {
					return err
				}
				continue
			}
			complete[i] = true
			name := refRootName(stage, ref)
			entry, err := p.rec.GetRoot(ctx, "", name)
			if err != nil {
				return err
			}
			if entry == nil {
				holds = append(holds, block.NamedRoot{Name: name, Ref: ref, Lease: lease})
			}
		}
		if len(holds) == 0 {
			return nil
		}
		_, err := v.land(ctx, p, "", nil, holds)
		return err
	})
	if err != nil {
		return nil, err
	}
	settled = holds
	return complete, nil
}
