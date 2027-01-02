package block

import (
	"context"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/hash"
)

// PendingStore keeps the blocks put through it in memory and stores them only
// when a named root moves onto a block that reaches them. A writer whose record
// of a change is not its blocks, such as a SharedObject whose operation log
// rebuilds a World, writes every intermediate tree through it, and only the
// trees a root references reach the store: a page written and replaced between
// two named roots never enters the Volume's graph.
//
// Reads serve a kept block first, then the inner store. SetRoots adds to its
// entries every kept block a moved root reaches, so the root and its tree land
// in one transaction, and drops them from memory once the inner store holds
// them. Sweep drops the kept blocks no live root reaches. A put through a stage
// a writer opened with OpenStage goes to the inner store's stage at once, with
// the kept blocks below it, and a put past the memory bound goes to the stage
// OpenOverflowStage opened. Either stage holds the block until its writer's
// root does. An unstaged put the store cannot keep, past the bound or without
// its child list, fails whole with ErrUnheldPut: nothing would hold it in the
// inner store.
//
// Invariants:
//   - A kept block carries its complete child list, and each child is kept or
//     was put to the inner store, so a walk from a root through kept blocks
//     never reads the inner store to find a child. The writer holds each
//     stored child while a kept block references it, under a root, a stage
//     or a pin of its own, until it takes any pin it needs.
//   - A put past the bound, or through a stage OpenStage opened, stores the
//     kept blocks below the entry with it and keeps them, so a block the
//     inner store holds references only blocks it holds and the kept Worlds
//     still find their pages here.
//   - A stage OpenStage opened keeps no block, unless SetKeepStaged or
//     SetKeepStagedMaxBytes turned keeping on. Without keeping, such a stage
//     serves a writer that builds a tree apart from the head and later
//     references its root in a short write: the tree reaches the inner store
//     while it is built, outside that turn, and the move that references it
//     walks no kept block. With SetKeepStagedMaxBytes, small builds stay in
//     memory to land in SetRoots, while a larger build spills every put from
//     its first spill on, its top included. A
//     keeping stage's Sync stores its kept trees under the stage before it
//     fences, so a durability fence never covers a block held only in memory.
//   - Once the store's owner ends and calls SpillStages, every block written
//     through an open keeping stage is stored under that stage, and the
//     stage keeps nothing more, so a writer that references the stage's tree
//     through another store over the same bucket references stored blocks.
//   - A kept block's held refs, such as a cross-bucket root, keep what they
//     reach as its child refs do: every walk follows both, so a root lands,
//     and a sweep keeps, a kept block only a held ref reaches.
//   - A kept block leaves memory only once the inner store holds it under a
//     root moved in the same transaction and no stage or pin holds it, when
//     the landing's drop finds no kept block referencing it, or when a
//     sweep finds that no root it is given, no block an open stage or pin
//     holds, and no block kept after the sweep's mark reaches it, or when
//     RmBlock removes it. The sweep checks the holds and marks again under the
//     lock it drops with, and walks from those its first walk missed.
//   - A landing that moves only history roots (NamedRoot.History) forgets
//     every block it stored that no stage or pin holds or reaches through
//     kept blocks, even one a kept block references: the history root holds
//     that block until a move holds the tree that references it, as for any
//     child that was never kept. Otherwise each landing would store again
//     every block of the tree that is still in use, and those blocks would
//     stay in memory as long as the tree uses them. HistoryLanding.tla in
//     core/space/world checks the rule against the World histories.
//   - Any other landing forgets no block a kept block references. A held block may
//     reference a kept block its holder did not put, and the holder's landing
//     stores only the kept blocks it reaches: a block forgotten here would be
//     held in the inner store only by a root that may move off before the
//     holder lands, and the holder's root would then reference a freed block.
//     Kept, the block is stored again by the holder's landing, or forgotten
//     by the sweep that finds nothing holding it. The drop visits a landed
//     tree parents first, so a tree no held block reaches still leaves memory
//     whole in its own landing.
//   - A block a live pin reaches is never freed, from memory or from the
//     inner store. A pin on a kept root no landing stored holds every kept
//     block the root reaches, so neither a sweep nor a landing's drop forgets
//     one. It holds the root before it walks the tree in slices, so a sweep
//     keeps the tree through the walk, and no drop forgets a block while a
//     pin walks. It holds the stored blocks those reference, the kept tree's
//     stored frontier, under a leased stage of the inner store that the
//     collector of any process sees. It takes both while the caller's own
//     hold on the root stands, as block.PinRoot requires. Once a landing
//     stores the root, the pin takes a pin in the inner store under the
//     writer's turn, while the moved root still holds the whole tree, and
//     only then lets go of the kept tree and the stage. A pin still taking
//     its stage when its root lands sees the stored mark as its stage is
//     taken, under the lock the landing's drop marks it under, and moves
//     itself while the caller's hold stands. A pin whose move fails stays in
//     memory and clears the stored mark of every block it holds, so the next
//     landing that reaches them stores them again. A pin on a kept
//     block a landing stored pins it in the inner store at once, and holds
//     it in memory instead only when the inner store reports it not found.
//     Pins on one root share one hold, so a repeat pin costs no walk or
//     write. A pin that failed leaves the shared set before it wakes the
//     pins sharing it, and a sharer whose own context is live takes a new
//     pin when the failure was the first pinner's context ending.
//   - Each kept block's children that are not kept were put to the inner
//     store, so ListStoredFrontier lists only stored blocks. Forgets counts,
//     before the block leaves, each forget that may end the only reference
//     to a stored block other than a landing: the root a landing moves holds
//     what the forgotten blocks referenced.
//   - A flushed block is stored under its Flush's stage until the Flush is
//     released, and no Flush releases while a SetRoots or Flush that left out
//     a flushed block is open, so the move that references it references a
//     block the inner store holds.
type PendingStore struct {
	// StoreOps is the inner store. Methods PendingStore does not override
	// pass through to it.
	StoreOps

	// mtx guards kept, keptBytes, held and each open stage's keys. It is never
	// held across I/O. Reads of kept blocks and the walk SetRoots makes under
	// a moved root share it, so a read does not wait for a walk.
	mtx sync.RWMutex
	// kept holds the blocks put and not yet stored, by reference.
	kept map[pendingKey]*PutBatchEntry
	// heldLandings makes a landing of history roots keep the blocks kept
	// blocks reference, as any other landing does. See HistoryForgetEnv.
	heldLandings bool
	// held counts, by key, the open stages that put each kept block. Sweep
	// keeps a held block and what it reaches: its writer has not referenced
	// its root yet.
	held map[pendingKey]int
	// flushed counts, by key, the open Flushes that stored each kept block
	// under their stage. SetRoots puts no flushed block again.
	flushed map[pendingKey]int
	// skipping counts the SetRoots in flight and the open Flushes that left
	// out a block an open Flush stored, and deferred holds the flush stage
	// releases that wait for the last of them to end. A walk that holds mtx
	// shared adds to skipping, so skipping is atomic. It is read and
	// lowered under mtx held exclusive.
	skipping atomic.Int64
	deferred []func()
	// stored marks the kept blocks a landing stored, which a stage or pin
	// keeps in memory.
	stored map[pendingKey]struct{}
	// pins are the pins on kept roots no landing stored when they were
	// taken, by root key, until their last release.
	pins map[pendingKey]*pendingPin
	// memoryPins counts, by root key, the pins WithMemoryPin took. Sweeps
	// keep what the roots reach, and nothing else regards them.
	memoryPins map[pendingKey]int
	// walking counts the first pins walking their kept trees. While any
	// walks, a landing's drop marks its blocks stored and leaves them in
	// unforgotten, since a walking pin may reach one it has not held yet, and
	// the last walker to finish forgets those still unheld.
	walking int
	// unforgotten are the stored blocks drops left kept while a pin walked.
	unforgotten []pendingKey
	// referrers counts, by key, the refs and held refs the kept blocks hold to
	// each block, kept or stored. A landing's drop forgets only a block with
	// none.
	referrers map[pendingKey]int
	// keptAt is the put sequence at which each kept block was kept. A sweep
	// drops only blocks kept before its mark.
	keptAt map[pendingKey]uint64
	// seq counts the puts that kept a block.
	seq uint64
	// keptBytes is the total data length of kept.
	keptBytes int
	// maxBytes bounds keptBytes. A put past it goes to its stage.
	maxBytes int
	// keepStaged makes a stage OpenStage opened keep its puts while the bound
	// allows, as an overflow stage does, instead of storing them at once.
	keepStaged atomic.Bool
	// keepStagedMaxBytes, when positive, makes a stage OpenStage opened keep
	// its puts up to that per-stage byte cap before spilling to the inner
	// Volume stage, so small staged object writes land in SetRoots while large
	// imports spill outside the writer's turn.
	keepStagedMaxBytes atomic.Int64
	// forgets counts the sweeps that forgot a block and the RmBlock calls,
	// each added before the blocks leave.
	forgets atomic.Uint64
	// stages are the open keeping stages, which SpillStages stores. Guarded
	// by mtx.
	stages map[*pendingStage]struct{}
	// spilled stops every stage keeping its puts, once SpillStages ran. It is
	// set under mtx, so a stage OpenStage registers under mtx is either in
	// the set SpillStages reads or opened after it and keeps nothing.
	spilled atomic.Bool
}

// NewPendingStore returns a PendingStore over inner that keeps at most
// maxBytes of blocks in memory.
func NewPendingStore(inner StoreOps, maxBytes int) *PendingStore {
	return &PendingStore{
		StoreOps:  inner,
		kept:      make(map[pendingKey]*PutBatchEntry),
		held:      make(map[pendingKey]int),
		flushed:   make(map[pendingKey]int),
		keptAt:    make(map[pendingKey]uint64),
		referrers: make(map[pendingKey]int),
		stored:    make(map[pendingKey]struct{}),
		pins:      make(map[pendingKey]*pendingPin),
		stages:    make(map[*pendingStage]struct{}),
		maxBytes:  maxBytes,

		memoryPins:   make(map[pendingKey]int),
		heldLandings: os.Getenv(HistoryForgetEnv) == "off",
	}
}

// HistoryForgetEnv identifies the environment variable that turns off
// forgetting the blocks a landing of history roots stored while a kept block
// references them, when set to "off". It is the fallback while the rule is new.
const HistoryForgetEnv = "SPACEWAVE_BLOCK_HISTORY_FORGET"

// Full reports whether the kept blocks reached half the bound, so the writer
// references a tree before more puts must go to a stage.
func (s *PendingStore) Full() bool {
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	return s.keptBytes >= s.maxBytes/2
}

// SetKeepStaged sets whether a stage OpenStage opens afterwards keeps its
// puts in memory while the bound allows, storing them only when a root moves
// onto them, instead of storing each at once. Keeping saves the Volume the
// pages a staged writer replaces before referencing its root, but the move that
// references a staged tree then stores the whole tree in one transaction, under
// whatever turn that move holds. It is off by default.
func (s *PendingStore) SetKeepStaged(keep bool) {
	s.keepStaged.Store(keep)
}

// SetKeepStagedMaxBytes sets a per-stage byte cap for stages OpenStage opens
// afterwards. While positive, each stage keeps its puts in memory up to
// maxBytes (and the store's maxBytes) using a lazy inner stage. From its first
// put that does not fit on, the stage spills every put to the inner Volume
// stage outside the adopting writer's turn.
func (s *PendingStore) SetKeepStagedMaxBytes(maxBytes int) {
	if maxBytes < 0 {
		maxBytes = 0
	}
	s.keepStagedMaxBytes.Store(int64(maxBytes))
}

// KeptBytes returns the total data length of the kept blocks.
func (s *PendingStore) KeptBytes() int {
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	return s.keptBytes
}

// GetSupportedFeatures reports the inner store's features, and that the store
// buffers its own puts: they are readable from memory at once, so a World
// engine that defers durability writes to it directly.
func (s *PendingStore) GetSupportedFeatures() StoreFeature {
	return s.StoreOps.GetSupportedFeatures() | StoreFeatureSelfBuffered
}

// BeginReadOperation returns the store itself, so a scoped read still serves
// the kept blocks.
func (s *PendingStore) BeginReadOperation(context.Context) (StoreOps, func(), error) {
	return s, func() {}, nil
}

// PutBlock keeps a block whose refs are known while the bound allows, and
// refuses any other with ErrUnheldPut: only a stage holds a stored one.
func (s *PendingStore) PutBlock(ctx context.Context, data []byte, opts *PutOpts) (*BlockRef, bool, error) {
	// Refuse a block that cannot be kept.
	if !opts.GetRefsKnown() || opts.GetSync() {
		return nil, false, errors.Wrap(ErrUnheldPut, "pending store keeps only a block with its child list, unsynced")
	}

	// Keep it.
	ref, err := BuildBlockRef(data, opts)
	if err != nil {
		return nil, false, err
	}
	existed, _, err := s.put(ctx, nil, nil, true, []*PutBatchEntry{{Ref: ref, Data: data, Refs: opts.GetRefs(), HeldRefs: opts.GetHeldRefs(), RefsKnown: true}})
	if err != nil {
		return nil, false, err
	}
	return ref, existed[0], nil
}

// PutBlockBatch keeps the entries, each with a complete child list, while the
// bound allows, and refuses the batch whole with ErrUnheldPut otherwise: only
// a stage holds a stored one. A kept entry reports whether it was kept
// already.
func (s *PendingStore) PutBlockBatch(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	if err := verifyKeepable(entries); err != nil {
		return nil, err
	}
	existed, _, err := s.put(ctx, nil, nil, true, entries)
	return existed, err
}

// verifyKeepable hashes each entry put may keep, refusing one whose bytes do
// not match its ref with ErrBlockRefMismatch. The rest go to a store that
// hashes them itself.
func verifyKeepable(entries []*PutBatchEntry) error {
	for _, e := range entries {
		if !e.RefsKnown || e.Tombstone || e.sealed {
			continue
		}
		if err := VerifyPut(e.Ref, e.Data); err != nil {
			return err
		}
	}
	return nil
}

// put keeps the entries it can and puts the rest to dst, reporting whether it
// put any. With no dst it keeps all of them or, when any cannot be kept, none,
// and returns ErrUnheldPut. Without keep it keeps none and puts all of them to
// dst, which must be set. Each entry kept through hold, when set, is held until
// the hold is released. The kept blocks an entry put to dst references are
// stored with it and stay kept, so the Worlds that reference them still find
// them here. Tombstones are refused: a kept block may be reached by any kept
// World.
// The caller has hashed each entry put may keep: PutBlock builds its ref from
// the bytes, and a batch passes verifyKeepable.
func (s *PendingStore) put(ctx context.Context, dst StoreOps, hold *pendingHold, keep bool, entries []*PutBatchEntry) ([]bool, bool, error) {
	// Refuse tombstones before keeping anything.
	for _, e := range entries {
		if e.Tombstone {
			return nil, false, ErrPendingTombstone
		}
	}

	// Keep each entry with a child list that fits, in order, or with no dst
	// refuse a batch that does not fit whole.
	out := make([]bool, len(entries))
	var rest []*PutBatchEntry
	var restIdx []int
	s.mtx.Lock()
	if dst == nil && !s.fitsLocked(entries) {
		s.mtx.Unlock()
		return nil, false, errors.Wrap(ErrUnheldPut, "pending store is full and the put has no stage")
	}
	for i, e := range entries {
		key := pendingKeyOf(e.Ref)
		switch {
		case !keep || key == (pendingKey{}):
			rest, restIdx = append(rest, e), append(restIdx, i)
		case s.kept[key] != nil:
			out[i] = true
			s.seq++
			s.keptAt[key] = s.seq
			s.holdLocked(hold, key)
		case e.RefsKnown && s.keptBytes+len(e.Data) <= s.maxBytes:
			s.seq++
			s.kept[key], s.keptAt[key] = e, s.seq
			s.keptBytes += len(e.Data)
			s.referLocked(e, 1)
			s.holdLocked(hold, key)
		default:
			rest, restIdx = append(rest, e), append(restIdx, i)
		}
	}
	s.mtx.Unlock()

	// Gather the kept blocks the rest reference: a block the inner store holds
	// references only blocks it holds.
	if len(rest) == 0 {
		return out, false, nil
	}
	var children []*BlockRef
	for _, e := range rest {
		children = append(children, e.Refs...)
		children = append(children, e.HeldRefs...)
	}
	tree := s.reach(children)

	// Put them first, then the rest, keeping the tree.
	found, err := dst.PutBlockBatch(ctx, slices.Concat(tree, rest))
	if err != nil {
		return nil, true, err
	}
	for j, i := range restIdx {
		out[i] = found[len(tree)+j]
	}
	return out, true, nil
}

// fitsLocked reports whether every entry is kept already or has its child
// list and fits the bound with the others. The caller holds mtx.
func (s *PendingStore) fitsLocked(entries []*PutBatchEntry) bool {
	size := s.keptBytes
	for _, e := range entries {
		key := pendingKeyOf(e.Ref)
		if s.kept[key] != nil {
			continue
		}
		if !e.RefsKnown || key == (pendingKey{}) {
			return false
		}
		size += len(e.Data)
	}
	return size <= s.maxBytes
}

// liveRefCount returns the number of blocks e keeps alive: its child refs,
// then its held-only refs, such as a cross-bucket root. Every walk of the kept
// blocks follows both, so a root lands, and a sweep keeps, a kept block that
// only a held ref reaches.
func liveRefCount(e *PutBatchEntry) int {
	return len(e.Refs) + len(e.HeldRefs)
}

// liveRef returns the i-th block e keeps alive, in liveRefCount's order.
func liveRef(e *PutBatchEntry, i int) *BlockRef {
	if i < len(e.Refs) {
		return e.Refs[i]
	}
	return e.HeldRefs[i-len(e.Refs)]
}

// pendingKeyDigest bounds the digest a pendingKey holds. Every hash type's
// digest fits.
const pendingKeyDigest = 32

// pendingKey is the key of a block in kept: its hash type and digest, a
// comparable value, so building a key allocates nothing. A read of every block
// passes through lookup, and every walk keys each block it meets.
type pendingKey struct {
	// hashType is the hash type.
	hashType hash.HashType
	// size is the digest's length.
	size uint8
	// digest is the digest, zero past size.
	digest [pendingKeyDigest]byte
}

// pendingKeyOf returns the key of ref in kept. An empty ref, and a ref whose
// digest exceeds pendingKeyDigest, get the zero key, under which put keeps no
// block.
func pendingKeyOf(ref *BlockRef) pendingKey {
	// Give a digest the key cannot hold the zero key.
	h := ref.GetHash()
	digest := h.GetHash()
	if len(digest) == 0 || len(digest) > pendingKeyDigest {
		return pendingKey{}
	}

	// Copy the type and digest into the key.
	key := pendingKey{hashType: h.GetHashType(), size: uint8(len(digest))} //nolint:gosec // the digest fits pendingKeyDigest.
	copy(key.digest[:], digest)
	return key
}

// pendingHold is a set of kept blocks a stage or a pin holds: Sweep keeps
// each, and what it reaches, until the hold is released.
type pendingHold struct {
	// keys are the held blocks. Guarded by the PendingStore's mtx.
	keys map[pendingKey]struct{}
}

// newPendingHold returns an empty hold.
func newPendingHold() *pendingHold {
	return &pendingHold{keys: make(map[pendingKey]struct{})}
}

// holdLocked adds the kept block key to h, once per hold. A nil h holds
// nothing. The caller holds mtx.
func (s *PendingStore) holdLocked(h *pendingHold, key pendingKey) {
	if h == nil || h.keys == nil {
		return
	}
	if _, ok := h.keys[key]; ok {
		return
	}
	h.keys[key] = struct{}{}
	s.held[key]++
}

// release drops h's holds. Each block it held is stamped as kept now, so a
// sweep that took its mark while the hold stood keeps it: that sweep may have
// gathered its live roots before the holder referenced the block, such as a
// writer that admits its candidate and ends its stage mid-sweep.
//
// It takes the lock for at most dropSlice blocks at a time. Each block is
// released whole within one slice, so a sweep or drop between slices sees it
// held, or released and stamped.
func (s *PendingStore) release(h *pendingHold) {
	// Detach the keys, so no later holdLocked adds to them.
	s.mtx.Lock()
	keys := h.keys
	h.keys = nil

	// Release them, yielding the lock every dropSlice blocks.
	n := 0
	for key := range keys {
		if n++; n%dropSlice == 0 {
			s.yieldLocked()
		}
		if s.held[key]--; s.held[key] <= 0 {
			delete(s.held, key)
		}
		if s.kept[key] != nil {
			s.seq++
			s.keptAt[key] = s.seq
		}
	}
	s.mtx.Unlock()
}

// lookup returns the kept entry of ref, or nil.
func (s *PendingStore) lookup(ref *BlockRef) *PutBatchEntry {
	// Skip the key when nothing is kept.
	if ref.GetEmpty() {
		return nil
	}
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	if len(s.kept) == 0 {
		return nil
	}

	// Find the kept entry.
	return s.kept[pendingKeyOf(ref)]
}

// Unflushed returns ref's kept block, and true when it is kept and no open
// Flush stored it, so the next Flush or SetRoots that reaches it stores it. A
// stage that stored it at put time does not keep it. It costs one map lookup
// under the read lock.
func (s *PendingStore) Unflushed(ref *BlockRef) (UnflushedBlock, bool) {
	// Look the ref up among the kept blocks no open Flush stored.
	if ref.GetEmpty() {
		return UnflushedBlock{}, false
	}
	key := pendingKeyOf(ref)
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	e := s.kept[key]
	if e == nil || s.flushed[key] != 0 {
		return UnflushedBlock{}, false
	}
	return UnflushedBlock{Kind: e.Kind, Size: len(e.Data), Refs: e.Refs, HeldRefs: e.HeldRefs}, true
}

// Unstored reports whether ref's block is kept and no root move stored it since
// it was kept, so only memory is known to have it whole. It also reports a
// stored block that was forgotten and kept again. It costs one map lookup under
// the read lock.
func (s *PendingStore) Unstored(ref *BlockRef) bool {
	// Skip the key for no block.
	if ref.GetEmpty() {
		return false
	}

	// Look the kept block up among the stored ones.
	key := pendingKeyOf(ref)
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	_, stored := s.stored[key]
	return s.kept[key] != nil && !stored
}

// GetBlock serves a kept block, or reads the inner store. A kept block's
// decoded form may enter the shared pool: Sweep reports each block it forgets.
func (s *PendingStore) GetBlock(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	return s.reads(s.StoreOps).GetBlock(ctx, ref)
}

// GetStoredBlock serves a kept block with its child list, or reads the inner
// store.
func (s *PendingStore) GetStoredBlock(ctx context.Context, ref *BlockRef) (*StoredBlock, error) {
	return s.reads(s.StoreOps).GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch serves the kept blocks with their child lists and reads
// the rest from the inner store as one batch.
func (s *PendingStore) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	return s.reads(s.StoreOps).GetStoredBlockBatch(ctx, refs, fn)
}

// GetBlockExists reports a kept block, or asks the inner store.
func (s *PendingStore) GetBlockExists(ctx context.Context, ref *BlockRef) (bool, error) {
	return s.reads(s.StoreOps).GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch reports the kept blocks and asks the inner store about
// the rest.
func (s *PendingStore) GetBlockExistsBatch(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return s.reads(s.StoreOps).GetBlockExistsBatch(ctx, refs)
}

// StatBlock reports a kept block's size, or asks the inner store.
func (s *PendingStore) StatBlock(ctx context.Context, ref *BlockRef) (*BlockStat, error) {
	return s.reads(s.StoreOps).StatBlock(ctx, ref)
}

// GetCopySource returns the kept blocks over the inner store's copy source,
// so a graph copy from the store reads what its inner store's copy reads,
// without the inner store's fills.
func (s *PendingStore) GetCopySource() StoreOps {
	inner := s.StoreOps
	if cs, ok := inner.(CopySource); ok {
		inner = cs.GetCopySource()
	}
	return s.reads(inner)
}

// reads returns the kept blocks over inner.
func (s *PendingStore) reads(inner StoreOps) pendingReads {
	return pendingReads{StoreOps: inner, s: s}
}

// pendingReads serves the kept blocks of a PendingStore, then reads its inner
// store, or that store's copy source.
type pendingReads struct {
	// StoreOps is the store read after the kept blocks.
	StoreOps
	// s holds the kept blocks.
	s *PendingStore
}

// GetBlock serves a kept block, or reads the inner store.
func (r pendingReads) GetBlock(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	gen := DurableReadGeneration()
	if e := r.s.lookup(ref); e != nil {
		MarkDurableRead(ctx, ref, gen)
		markCarriedRead(ctx, ref, e.carried)
		return e.Data, true, nil
	}
	return r.StoreOps.GetBlock(ctx, ref)
}

// keptStoredBlock returns the stored form of a kept entry: its walker refs and
// its held-only refs, each kept apart, shared with the store and read only.
func keptStoredBlock(e *PutBatchEntry) *StoredBlock {
	return &StoredBlock{Data: e.Data, Refs: e.Refs, HeldRefs: e.HeldRefs, RefsSource: AssertedIf(e.RefsKnown)}
}

// GetStoredBlock serves a kept block with its child list, or reads the inner
// store.
func (r pendingReads) GetStoredBlock(ctx context.Context, ref *BlockRef) (*StoredBlock, error) {
	gen := DurableReadGeneration()
	if e := r.s.lookup(ref); e != nil {
		MarkDurableRead(ctx, ref, gen)
		markCarriedRead(ctx, ref, e.carried)
		return keptStoredBlock(e), nil
	}
	return r.StoreOps.GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch serves the kept blocks with their child lists and reads
// the rest from the inner store as one batch.
func (r pendingReads) GetStoredBlockBatch(ctx context.Context, refs []*BlockRef, fn StoredBlockFunc) error {
	gen := DurableReadGeneration()
	var rest []int
	for i, ref := range refs {
		e := r.s.lookup(ref)
		if e == nil {
			rest = append(rest, i)
			continue
		}
		MarkDurableRead(ctx, ref, gen)
		markCarriedRead(ctx, ref, e.carried)
		if err := fn(i, keptStoredBlock(e), nil); err != nil {
			return err
		}
	}
	return GetStoredBlockBatchAt(ctx, r.StoreOps, refs, rest, fn)
}

// GetBlockExists reports a kept block, or asks the inner store.
func (r pendingReads) GetBlockExists(ctx context.Context, ref *BlockRef) (bool, error) {
	if r.s.lookup(ref) != nil {
		return true, nil
	}
	return r.StoreOps.GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch reports the kept blocks and asks the inner store about
// the rest.
func (r pendingReads) GetBlockExistsBatch(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	// Answer the kept blocks.
	out := make([]bool, len(refs))
	var rest []*BlockRef
	var restIdx []int
	for i, ref := range refs {
		if r.s.lookup(ref) != nil {
			out[i] = true
			continue
		}
		rest, restIdx = append(rest, ref), append(restIdx, i)
	}

	// Ask the inner store about the rest.
	if len(rest) == 0 {
		return out, nil
	}
	found, err := r.StoreOps.GetBlockExistsBatch(ctx, rest)
	if err != nil {
		return nil, err
	}
	for j, i := range restIdx {
		out[i] = found[j]
	}
	return out, nil
}

// StatBlock reports a kept block's size, or asks the inner store.
func (r pendingReads) StatBlock(ctx context.Context, ref *BlockRef) (*BlockStat, error) {
	if e := r.s.lookup(ref); e != nil {
		return &BlockStat{Ref: ref, Size: int64(len(e.Data))}, nil
	}
	return r.StoreOps.StatBlock(ctx, ref)
}

// RmBlock forgets a kept block, held or not, and removes it from the inner
// store. A hold on it then leaves ListStoredFrontier unable to list what the
// block referenced.
func (s *PendingStore) RmBlock(ctx context.Context, ref *BlockRef) error {
	// Count the forget before the block leaves memory, then remove it.
	s.forgets.Add(1)
	s.mtx.Lock()
	s.forgetLocked(pendingKeyOf(ref))
	s.mtx.Unlock()
	return s.StoreOps.RmBlock(ctx, ref)
}

// SetRoots stores entries and every kept block a moved root or an entry
// reaches, and moves the roots, in one inner SetRoots, then drops the stored
// blocks from memory. A root may reference an entry, such as a new block
// referencing several kept trees, so the walk starts from each entry's children
// too. A block an open Flush stored is not put again: its stage holds it until
// the move references it. The walk still descends through it, since a block
// kept below it after the flush's walk may be one no store holds.
func (s *PendingStore) SetRoots(ctx context.Context, entries []*PutBatchEntry, roots []NamedRoot) error {
	// Gather the kept trees under the moved roots and the entries.
	refs := make([]*BlockRef, 0, len(roots))
	for _, root := range roots {
		refs = append(refs, root.Ref)
	}
	for _, e := range entries {
		refs = append(refs, e.Refs...)
		refs = append(refs, e.HeldRefs...)
	}
	tree, keys, _ := s.reachSliced(refs, false)

	// Store kept children before the entries that reference them, skipping
	// blocks an open flush already stored, and move the roots.
	batch, landed := s.unflushed(tree, keys)
	err := s.StoreOps.SetRoots(ctx, slices.Concat(batch, entries), roots)
	landed()
	if err != nil {
		return err
	}
	s.pinStored(ctx, s.drop(keys, !s.heldLandings && onlyHistory(roots)))
	return nil
}

// onlyHistory reports whether roots moves a name onto a block and every such
// move is a history root's.
func onlyHistory(roots []NamedRoot) bool {
	moved := false
	for _, root := range roots {
		if root.Ref.GetEmpty() {
			continue
		}
		if !root.History {
			return false
		}
		moved = true
	}
	return moved
}

// reach returns the kept blocks the roots reach, children before parents.
func (s *PendingStore) reach(roots []*BlockRef) []*PutBatchEntry {
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	return s.reachLocked(roots, make(map[pendingKey]struct{}))
}

// reachLocked is reach for a caller holding mtx, shared or exclusive. It
// adds each block it returns to seen, and neither returns nor descends into a
// block seen holds already.
func (s *PendingStore) reachLocked(roots []*BlockRef, seen map[pendingKey]struct{}) []*PutBatchEntry {
	// Walk the kept blocks from each root, depth first, emitting each block
	// after its kept children.
	var out []*PutBatchEntry
	type frame struct {
		key   pendingKey
		e     *PutBatchEntry
		child int
	}
	for _, root := range roots {
		if root.GetEmpty() {
			continue
		}
		key := pendingKeyOf(root)
		e := s.kept[key]
		if _, ok := seen[key]; ok || e == nil {
			continue
		}
		seen[key] = struct{}{}
		stack := []frame{{key: key, e: e}}
		for len(stack) != 0 {
			top := &stack[len(stack)-1]
			if top.child < liveRefCount(top.e) {
				ref := liveRef(top.e, top.child)
				top.child++
				ckey := pendingKeyOf(ref)
				if _, ok := seen[ckey]; ok {
					continue
				}
				if ce := s.kept[ckey]; ce != nil {
					seen[ckey] = struct{}{}
					stack = append(stack, frame{key: ckey, e: ce})
				}
				continue
			}
			out = append(out, top.e)
			stack = stack[:len(stack)-1]
		}
	}
	return out
}

// drop lands the kept blocks with keys, a landed tree's keys children before
// parents, as reachSliced returns them. It marks each stored, then reverses
// keys in place and forgets them parents first through forgetSliced, so each
// forgotten parent clears its children's referrers before their checks: a
// tree no held block reaches leaves memory whole. A kept one stays until a
// sweep finds it unreached. With history, only history roots landed the tree,
// and forgetHistory first forgets the blocks other kept blocks reference. It
// returns the ready memory pins on the roots among keys, which pinStored moves
// to the inner store before the moved root lets go of the tree.
func (s *PendingStore) drop(keys []pendingKey, history bool) []*pendingPin {
	// Mark every block before any is forgotten.
	landed := s.markStored(keys)

	// Forget parents before their children.
	slices.Reverse(keys)
	if history {
		s.forgetHistory(keys)
	}
	s.forgetSliced(keys)
	return landed
}

// forgetHistory forgets each of keys, blocks a landing of history roots
// stored, that no stage or pin holds or reaches through kept blocks. It leaves
// a block the holds reach, whose holder may land a root of its own over it,
// and leaves every block while a pin walks, since that pin may reach one it has
// not held yet. forgetSliced and the sweeps decide the blocks it leaves.
//
// It takes the lock for at most dropSlice keys at a time and finds what the
// holds reach again under each, so a hold taken between slices protects what
// it reaches. Cost per slice: one visit of each held block's child refs and of
// each kept block only they reach, usually the few blocks open writers staged.
func (s *PendingStore) forgetHistory(keys []pendingKey) {
	for slice := range slices.Chunk(keys, dropSlice) {
		s.mtx.Lock()
		if s.walking != 0 {
			s.mtx.Unlock()
			return
		}
		guarded := s.heldReachLocked()
		for _, key := range slice {
			_, stored := s.stored[key]
			if _, ok := guarded[key]; stored && !ok && s.held[key] == 0 {
				s.forgetLocked(key)
			}
		}
		s.mtx.Unlock()
	}
}

// heldReachLocked returns the kept blocks that the held blocks reach and no
// stage or pin holds itself. The caller holds mtx.
func (s *PendingStore) heldReachLocked() map[pendingKey]struct{} {
	// Visit the unheld kept children of a block, noting each once.
	reached := make(map[pendingKey]struct{})
	var walk []*PutBatchEntry
	visit := func(e *PutBatchEntry) {
		for i := range liveRefCount(e) {
			key := pendingKeyOf(liveRef(e, i))
			child := s.kept[key]
			if _, ok := reached[key]; ok || child == nil || s.held[key] != 0 {
				continue
			}
			reached[key] = struct{}{}
			walk = append(walk, child)
		}
	}

	// Start from the held blocks, then descend through what they reach.
	for key := range s.held {
		if e := s.kept[key]; e != nil {
			visit(e)
		}
	}
	for len(walk) != 0 {
		e := walk[len(walk)-1]
		walk = walk[:len(walk)-1]
		visit(e)
	}
	return reached
}

// markStored marks the kept blocks with keys stored, dropSlice blocks per
// hold of the lock, and returns the ready memory pins on the roots among
// them.
func (s *PendingStore) markStored(keys []pendingKey) []*pendingPin {
	var landed []*pendingPin
	for i := 0; i < len(keys); i += dropSlice {
		s.mtx.Lock()
		for _, key := range keys[i:min(i+dropSlice, len(keys))] {
			if s.kept[key] == nil {
				continue
			}
			if p := s.pins[key]; p != nil && p.hold != nil && p.isReady() {
				landed = append(landed, p)
			}
			s.stored[key] = struct{}{}
		}
		s.mtx.Unlock()
	}
	return landed
}

// forgetDeferred forgets the blocks drops deferred while pins walked that
// are still stored, unheld and unreferenced, in the order drop deferred
// them, counting the forget first: the root the deferring landing moved may
// have moved on since.
func (s *PendingStore) forgetDeferred(keys []pendingKey) {
	if len(keys) != 0 {
		s.forgets.Add(1)
	}
	s.forgetSliced(keys)
}

// forgetSliced runs forgetSliceLocked over keys, parents first, one slice
// per hold of the lock, until it forgot or deferred them all. Every sliced
// forget goes through it, so one that sees a walk hands the walk its whole
// remainder in order.
func (s *PendingStore) forgetSliced(keys []pendingKey) {
	for len(keys) != 0 {
		s.mtx.Lock()
		keys = s.forgetSliceLocked(keys)
		s.mtx.Unlock()
	}
}

// forgetSliceLocked forgets the first dropSlice of keys that are stored,
// unheld and unreferenced, and returns the keys after them. Keys come
// parents first, so forgetting a parent clears its child's referrer before
// the child's check. While a pin walks, it forgets nothing: it hands every
// key left to unforgotten in that order and returns none, since a walking
// pin may reach one it has not held yet, and a later slice checked once the
// walk ended could find a child whose parent the walk's end has yet to
// forget. The caller holds mtx.
func (s *PendingStore) forgetSliceLocked(keys []pendingKey) []pendingKey {
	if s.walking != 0 {
		s.unforgotten = append(s.unforgotten, keys...)
		return nil
	}
	n := min(len(keys), dropSlice)
	for _, key := range keys[:n] {
		if _, stored := s.stored[key]; stored && s.held[key] == 0 && s.referrers[key] == 0 {
			s.forgetLocked(key)
		}
	}
	return keys[n:]
}

// pinStored moves each memory pin in landed to a pin in the inner store.
// SetRoots calls it before it returns, while the root it moved still holds
// the whole tree. A pin whose move fails stays a memory pin.
func (s *PendingStore) pinStored(ctx context.Context, landed []*pendingPin) {
	for _, p := range landed {
		_ = s.movePin(ctx, p)
	}
}

// movePin moves the memory pin p on a stored root to a pin in the inner
// store, and then releases its hold on the kept tree and its frontier stage.
// The caller holds something in the inner store that reaches p's root. When
// the inner pin fails, p stays a memory pin and the blocks it holds lose
// their stored mark, so the next landing that reaches them stores them again
// rather than reference copies the inner store may free.
func (s *PendingStore) movePin(ctx context.Context, p *pendingPin) error {
	// Pin the stored root in the inner store.
	inner, err := PinRoot(ctx, s.StoreOps, p.ref)
	if err != nil {
		s.mtx.Lock()
		if s.pins[p.key] == p && p.hold != nil {
			for key := range p.hold.keys {
				delete(s.stored, key)
			}
		}
		s.mtx.Unlock()
		return err
	}

	// Swap it in for the memory holds, unless a release or another move came
	// first.
	s.mtx.Lock()
	var hold *pendingHold
	var frontier func()
	if s.pins[p.key] == p && p.hold != nil {
		p.inner, inner = inner, nil
		hold, frontier = p.hold, p.frontier
		p.hold, p.frontier = nil, nil
	}
	s.mtx.Unlock()

	// Release what the swap replaced, or the unused inner pin.
	if inner != nil {
		inner()
	}
	if hold != nil {
		s.release(hold)
	}
	if frontier != nil {
		frontier()
	}
	return nil
}

// forgetLocked forgets the kept block with key, if kept. The caller holds
// mtx.
func (s *PendingStore) forgetLocked(key pendingKey) {
	if e := s.kept[key]; e != nil {
		s.referLocked(e, -1)
		s.keptBytes -= len(e.Data)
		delete(s.kept, key)
		delete(s.keptAt, key)
		delete(s.stored, key)
	}
}

// referLocked adds delta to the referrer count of each block the kept entry
// e references. The caller holds mtx.
func (s *PendingStore) referLocked(e *PutBatchEntry, delta int) {
	for i := range liveRefCount(e) {
		key := pendingKeyOf(liveRef(e, i))
		if key == (pendingKey{}) {
			continue
		}
		if s.referrers[key] += delta; s.referrers[key] <= 0 {
			delete(s.referrers, key)
		}
	}
}

// SweepMark returns the mark a caller takes before it gathers the live roots
// of a Sweep. Blocks kept after the mark belong to roots the caller may not
// have seen, so the Sweep keeps them.
func (s *PendingStore) SweepMark() uint64 {
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	return s.seq
}

// Sweep drops the kept blocks kept at or before mark that none of live
// reaches, keeping every block a stage or pin holds, every root a memory pin
// names, every block kept after mark, and what each of those reaches.
func (s *PendingStore) Sweep(live []*BlockRef, mark uint64) {
	// Mark what the live roots and the held blocks reach.
	reached := make(map[pendingKey]struct{})
	s.mtx.RLock()
	for key := range s.held {
		if e := s.kept[key]; e != nil {
			live = append(live, e.Ref)
		}
	}
	for key := range s.memoryPins {
		if e := s.kept[key]; e != nil {
			live = append(live, e.Ref)
		}
	}
	s.reachLocked(live, reached)
	s.mtx.RUnlock()

	// Gather the blocks no mark reached, and those of them a stage or pin
	// holds now or that were kept after mark: a hold taken since the held
	// set was read, or a release that stamped its blocks, protects the tree
	// below it, and a pin holds only its root.
	s.mtx.Lock()
	var unreached []pendingKey
	var since []*BlockRef
	for key, e := range s.kept {
		if _, ok := reached[key]; ok {
			continue
		}
		if s.held[key] != 0 || s.keptAt[key] > mark {
			since = append(since, e.Ref)
		}
		unreached = append(unreached, key)
	}

	// Drop the rest once the walk from those marks what they reach,
	// counting the forget first.
	s.reachLocked(since, reached)
	unreached = slices.DeleteFunc(unreached, func(key pendingKey) bool {
		_, ok := reached[key]
		return ok
	})
	if len(unreached) != 0 {
		s.forgets.Add(1)
	}
	forgot := make([]*BlockRef, 0, len(unreached))
	for _, key := range unreached {
		forgot = append(forgot, s.kept[key].Ref)
		s.forgetLocked(key)
	}
	s.mtx.Unlock()

	// Report them, so the decoded pool stops serving a block no store holds.
	for _, ref := range forgot {
		InvalidateRemovedBlock(ref)
	}
}

// KeepsBlocks is a store that reports blocks it keeps in memory, not yet
// stored, as present: a PendingStore, and each wrapper that forwards to one.
// GetStoredStore returns the view beneath it that reports a block only once it
// is stored, which a proof that a block is stored must ask. A wrapper that
// embeds a *PendingStore inherits the method. A wrapper that holds one behind
// a StoreOps field must implement it, or a proof through the wrapper counts
// kept blocks as stored. ForwardRoots is such a wrapper and does not forward
// it, since forwarding would drop an outer wrapper's own existence check, so
// no cursor over a Space World's pages may be built over one.
//
// Every new kind of cursor over a Space World's pages, including one rebuilt
// over another cursor's base store, must be added to
// TestSpaceCursorsProveOnlyStoredBlocks in core/space/world, which checks that
// it reads a kept block but never reports it as stored.
type KeepsBlocks interface {
	// GetStoredStore returns the view that reports only stored blocks.
	GetStoredStore() StoreOps
}

// StoredStore returns the view of store that reports a block only once it is
// stored: the GetStoredStore of a store that keeps blocks, else store.
func StoredStore(store StoreOps) StoreOps {
	if keeper, ok := store.(KeepsBlocks); ok {
		return keeper.GetStoredStore()
	}
	return store
}

// GetStoredStore returns the stored view of the inner store, which never
// reports a block this store only keeps.
func (s *PendingStore) GetStoredStore() StoreOps {
	return StoredStore(s.StoreOps)
}

// HoldsRoots reports whether the inner store holds pins and stages.
func (s *PendingStore) HoldsRoots() bool {
	return HoldsRoots(s.StoreOps)
}

// pendingPin is the shared pin on a kept root no landing stored when it was
// taken. It holds the root's kept tree in memory and the tree's stored
// frontier under a leased stage, and once a landing stores the root, a pin in
// the inner store instead.
type pendingPin struct {
	// ref is the pinned root.
	ref *BlockRef
	// key is ref's key in pins.
	key pendingKey
	// ready is closed once the frontier stage is taken or failed.
	ready chan struct{}
	// err is the frontier stage's failure, set before ready closes.
	err error
	// cancelled reports that err came from the first pinner's context
	// ending, set before ready closes.
	cancelled bool
	// refs counts the PinRoot calls sharing the pin. Guarded by the
	// PendingStore's mtx.
	refs int
	// hold holds every kept block the root reached when the pin was taken,
	// or is nil once the pin moved to the inner store. Guarded by the
	// PendingStore's mtx.
	hold *pendingHold
	// frontier releases the stage holding the kept tree's stored frontier,
	// or is nil. Guarded by the PendingStore's mtx.
	frontier func()
	// inner releases the inner store's pin, or is nil. Guarded by the
	// PendingStore's mtx.
	inner func()
}

// isReady reports whether the pin's frontier stage was taken or failed.
func (p *pendingPin) isReady() bool {
	select {
	case <-p.ready:
		return true
	default:
		return false
	}
}

// PinRoot holds ref until release. The caller must hold a named root, pin or
// stage that reaches ref while it takes the pin, as block.PinRoot requires.
// A kept ref no landing stored is pinned here: the pin holds every kept block
// ref reaches and, under a leased stage of the inner store, every stored block
// those reference, and the landing that stores ref moves the pin to the inner
// store. Pins on one such root share that hold. Any other ref is pinned in the
// inner store, and a kept one the inner store no longer finds is pinned here.
//
// Cost: the first pin on a kept root walks its kept tree, holding the lock for
// at most a slice of blocks at a time, and, when the tree references stored
// blocks, opens a stage and puts one block listing them. A repeat pin on a
// pinned root, and a pin on a stored root, walk and write nothing here.
//
// A memory pin (WithMemoryPin) only makes each sweep walk from ref. It costs a
// map entry, takes nothing in the inner store, and lets landings forget the
// blocks they store.
func (s *PendingStore) PinRoot(ctx context.Context, ref *BlockRef) (func(), error) {
	// Note a memory pin's root for the sweeps.
	if memoryPin(ctx) {
		return s.pinMemory(ref), nil
	}

	// Share or take a memory pin on a kept root no landing stored.
	if release, ok, err := s.pinKept(ctx, ref, false); ok {
		return release, err
	}

	// Pin a stored one in the inner store.
	release, err := PinRoot(ctx, s.StoreOps, ref)
	if err == nil || !errors.Is(err, ErrNotFound) {
		return release, err
	}

	// The inner store lost a stored block a stage still keeps here: pin it
	// here, so the next landing stores it again.
	if release, ok, perr := s.pinKept(ctx, ref, true); ok {
		return release, perr
	}
	return nil, err
}

// pinMemory makes sweeps keep what ref reaches until the returned release.
func (s *PendingStore) pinMemory(ref *BlockRef) func() {
	// Count the pin on a kept root. A stored one needs none.
	key := pendingKeyOf(ref)
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.kept[key] == nil {
		return func() {}
	}
	s.memoryPins[key]++

	// Uncount it once.
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mtx.Lock()
			defer s.mtx.Unlock()
			if s.memoryPins[key]--; s.memoryPins[key] <= 0 {
				delete(s.memoryPins, key)
			}
		})
	}
}

// pinKept shares or takes a memory pin on ref when ref is kept and no landing
// stored it, reporting false otherwise. With unstore, a kept ref marked stored
// loses the mark first.
func (s *PendingStore) pinKept(ctx context.Context, ref *BlockRef, unstore bool) (func(), bool, error) {
	// Share a pin on the root.
	key := pendingKeyOf(ref)
	s.mtx.Lock()
	if p := s.pins[key]; p != nil {
		p.refs++
		s.mtx.Unlock()
		release := s.pinRelease(p)
		select {
		case <-ctx.Done():
			release()
			return nil, true, context.Cause(ctx)
		case <-p.ready:
		}
		if p.err == nil {
			return release, true, nil
		}

		// Take a new pin when only the first pinner's context ended its pin.
		// The failed pin already left pins, so the retry does not find it.
		release()
		if p.cancelled && ctx.Err() == nil {
			return s.pinKept(ctx, ref, unstore)
		}
		return nil, true, p.err
	}

	// Pin only a kept ref no landing stored.
	if unstore {
		delete(s.stored, key)
	}
	if _, stored := s.stored[key]; s.kept[key] == nil || stored || key == (pendingKey{}) {
		s.mtx.Unlock()
		return nil, false, nil
	}

	// Register the pin and hold its root, which keeps the tree through a
	// sweep, and count the walk, which defers the drops that could forget a
	// block of the tree not held yet.
	p := &pendingPin{ref: ref, key: key, ready: make(chan struct{}), refs: 1, hold: newPendingHold()}
	s.pins[key] = p
	s.holdLocked(p.hold, key)
	s.walking++
	s.mtx.Unlock()

	// Hold the kept tree and gather the stored blocks it references.
	refs, held := s.walkTree(p)

	// Hold those under a stage while the caller's hold on the root stands. A
	// failed pin leaves pins at once, so a later pin tries again.
	frontier, err := s.holdFrontier(ctx, refs, held)
	s.mtx.Lock()
	p.frontier, p.err, p.cancelled = frontier, err, err != nil && ctx.Err() != nil
	if err != nil && s.pins[key] == p {
		delete(s.pins, key)
	}

	// Wake the pins sharing this one under the lock drop marks under: a
	// landing's drop either finds the pin ready and moves it, or marked the
	// root stored before this check.
	_, landed := s.stored[key]
	close(p.ready)
	s.mtx.Unlock()
	release := s.pinRelease(p)
	if err != nil {
		release()
		return nil, true, err
	}

	// Move a pin whose root landed while its stage opened, while the
	// caller's hold on the root stands. A root a collection already freed
	// stays a memory pin, as PinRoot's not-found fallback does: the pin holds
	// the kept tree and its whole stored frontier, and the failed move
	// cleared the tree's stored marks.
	if landed {
		if err := s.movePin(ctx, p); err != nil && !errors.Is(err, ErrNotFound) {
			release()
			return nil, true, err
		}
	}
	return release, true, nil
}

// walkTree runs holdTree for p as a counted walk, and ends the walk even if
// holdTree panics, forgetting what drops deferred once no pin walks. The
// caller counted the walk.
func (s *PendingStore) walkTree(p *pendingPin) (refs, held []*BlockRef) {
	defer func() {
		// Uncount the walk, then forget what drops deferred.
		s.mtx.Lock()
		deferred := s.endWalkLocked()
		s.mtx.Unlock()
		s.forgetDeferred(deferred)
	}()
	return s.holdTree(p)
}

// endWalkLocked uncounts a walk and returns the drops deferred while pins
// walked once it was the last, for the caller to pass to forgetDeferred
// after it releases mtx. The caller holds mtx.
func (s *PendingStore) endWalkLocked() []pendingKey {
	if s.walking--; s.walking != 0 {
		return nil
	}
	deferred := s.unforgotten
	s.unforgotten = nil
	return deferred
}

// holdTree holds every kept block p's root reaches under p's hold, and
// returns the stored frontier: the children of the tree's kept blocks that a
// landing stored or that are not kept, split into refs and held refs. A kept
// block a landing stored is held in memory, but in the inner store only by
// the root that landed it, which may move off before the pin moves, so the
// frontier lists it and its stored children too: the pin then holds the
// whole tree whatever happens to the roots that stored parts of it.
//
// It walks depth first under the lock, holding each block as it enters it,
// and yields the lock every dropSlice blocks. The caller registered p, holds
// its root and counts its walk, so between slices no sweep forgets a block
// the root reaches and no drop forgets any block; an entered block stays
// held. The hold doubles as the walk's visited set, so the walk keeps only
// its stack and the frontier.
func (s *PendingStore) holdTree(p *pendingPin) (refs, held []*BlockRef) {
	// Start at the held root.
	type frame struct {
		e     *PutBatchEntry
		child int
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	root := s.kept[p.key]
	if root == nil {
		return nil, nil
	}
	stack := []frame{{e: root}}
	seen := make(map[pendingKey]struct{})
	entered := 0

	// Visit each child of the top block, then leave it.
	for len(stack) != 0 {
		top := &stack[len(stack)-1]
		if top.child == liveRefCount(top.e) {
			stack = stack[:len(stack)-1]
			continue
		}
		i := top.child
		top.child++
		child := liveRef(top.e, i)
		if child.GetEmpty() {
			continue
		}

		// List a stored child in the frontier, once.
		ckey := pendingKeyOf(child)
		state, ce := s.pinChildLocked(p.hold, ckey)
		list := state == pinChildStored || state == pinChildKeptStored
		if state == pinChildStored {
			_, dup := seen[ckey]
			list = list && !dup
			if list && ckey != (pendingKey{}) {
				seen[ckey] = struct{}{}
			}
		}
		if list && i < len(top.e.Refs) {
			refs = append(refs, child)
		} else if list {
			held = append(held, child)
		}

		// Hold and enter a kept child the walk has not entered.
		if state != pinChildKept && state != pinChildKeptStored {
			continue
		}
		s.holdLocked(p.hold, ckey)
		stack = append(stack, frame{e: ce})

		// Yield the lock every dropSlice blocks.
		if entered++; entered%dropSlice == 0 {
			s.yieldLocked()
		}
	}
	return refs, held
}

// yieldLocked lets a goroutine waiting for mtx take it, then takes it again.
// Without the yield the unlocking goroutine retakes mtx at once, ahead of a
// waiter, until the waiter has waited a millisecond. The caller holds mtx.
func (s *PendingStore) yieldLocked() {
	s.mtx.Unlock()
	runtime.Gosched()
	s.mtx.Lock()
}

// pinChild is what a pin's walk finds at a child of a block it entered.
type pinChild int

const (
	// pinChildEntered is a kept child the walk already entered.
	pinChildEntered pinChild = iota
	// pinChildStored is a child that is not kept: the inner store holds it.
	pinChildStored
	// pinChildKept is a kept child no landing stored.
	pinChildKept
	// pinChildKeptStored is a kept child a landing stored.
	pinChildKeptStored
)

// pinChildLocked classifies the child with key for a walk holding under h,
// returning its kept entry when kept. The caller holds mtx.
func (s *PendingStore) pinChildLocked(h *pendingHold, key pendingKey) (pinChild, *PutBatchEntry) {
	// A child not kept is stored; a kept one is entered, or stored or not.
	e := s.kept[key]
	if e == nil {
		return pinChildStored, nil
	}
	if _, ok := h.keys[key]; ok {
		return pinChildEntered, e
	}
	if _, ok := s.stored[key]; ok {
		return pinChildKeptStored, e
	}
	return pinChildKept, e
}

// pinRelease returns the release of one share of p, which runs once.
func (s *PendingStore) pinRelease(p *pendingPin) func() {
	var once sync.Once
	return func() { once.Do(func() { s.unpin(p) }) }
}

// holdFrontier holds the stored blocks refs and held under a new stage of the
// inner store, by putting one block that references refs as children and held
// as held refs, and returns the stage's release. It holds nothing, returning
// nil, when there is nothing to hold or the inner store holds no roots.
func (s *PendingStore) holdFrontier(ctx context.Context, refs, held []*BlockRef) (func(), error) {
	// Skip a tree with no stored frontier, or a store that frees nothing.
	if len(refs)+len(held) == 0 || !HoldsRoots(s.StoreOps) {
		return nil, nil
	}

	// Build the block listing the frontier.
	data := []byte("block: pending pin frontier\n")
	for _, ref := range slices.Concat(refs, held) {
		data = append(data, ref.MarshalString()...)
		data = append(data, '\n')
	}
	ref, err := BuildBlockRef(data, nil)
	if err != nil {
		return nil, err
	}

	// Put it under a new stage, which holds it and what it references.
	stage, release, err := OpenStage(ctx, s.StoreOps)
	if err != nil {
		return nil, err
	}
	entry := &PutBatchEntry{Ref: ref, Data: data, Refs: refs, HeldRefs: held, RefsKnown: true}
	if _, err := stage.PutBlockBatch(ctx, []*PutBatchEntry{entry}); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// unpin releases one share of p. The last one releases its kept tree hold,
// its frontier stage and its inner pin.
func (s *PendingStore) unpin(p *pendingPin) {
	// Drop the share, and take the holds with the last one.
	s.mtx.Lock()
	if p.refs--; p.refs != 0 {
		s.mtx.Unlock()
		return
	}
	if s.pins[p.key] == p {
		delete(s.pins, p.key)
	}
	hold, frontier, inner := p.hold, p.frontier, p.inner
	p.hold, p.frontier, p.inner = nil, nil, nil
	s.mtx.Unlock()

	// Release the memory hold, then the stage and the inner pin.
	if hold != nil {
		s.release(hold)
	}
	if frontier != nil {
		frontier()
	}
	if inner != nil {
		inner()
	}
}

// OpenStage opens a stage on the inner store whose writes go to it at once,
// with the kept blocks below them, so the move that later references the staged
// tree stores nothing of it. With SetKeepStaged or SetKeepStagedMaxBytes on,
// the writes are kept here while the bound allows using a lazy inner stage,
// and spill to the inner stage past it, or once SpillStages runs.
func (s *PendingStore) OpenStage(ctx context.Context) (StoreOps, func(), error) {
	// Use a lazy inner stage when keeping is enabled, so small builds open none.
	maxStage := int(s.keepStagedMaxBytes.Load())
	if s.keepStaged.Load() || maxStage > 0 {
		lazy := &lazyStage{StoreOps: s.StoreOps}
		ps := &pendingStage{
			PendingStore:  s,
			stage:         lazy,
			hold:          newPendingHold(),
			keep:          true,
			maxStageBytes: maxStage,
		}
		if s.registerStage(ps) {
			return ps, func() {
				// Refuse later puts, leave the spill set, then end the holds.
				ps.released.Store(true)
				s.mtx.Lock()
				delete(s.stages, ps)
				s.mtx.Unlock()
				s.release(ps.hold)
				lazy.end()
			}, nil
		}
	}

	// Open an eager inner stage when staged writes store immediately.
	stage, release, err := OpenStage(ctx, s.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	ps := &pendingStage{PendingStore: s, stage: stage, hold: newPendingHold(), keep: false}
	return ps, func() {
		ps.released.Store(true)
		s.release(ps.hold)
		release()
	}, nil
}

// registerStage adds the keeping stage p to the stages SpillStages stores, and
// reports false, adding nothing, once SpillStages ran.
func (s *PendingStore) registerStage(p *pendingStage) bool {
	// Register unless a spill already ran, under the lock that orders both.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.spilled.Load() {
		return false
	}
	s.stages[p] = struct{}{}
	return true
}

// SpillStages stores the kept trees of every open keeping stage under the
// stage's inner stage, and makes every stage OpenStage opens store its later
// puts at once, as a stage without keeping does. The owner of the store calls it when it ends,
// such as a Space run or the Engine of a LocalAuthority: a writer may still
// hold a stage it opened here and reference the staged tree through another
// store over the same bucket, such as the successor's, whose root move stores
// only the blocks it keeps itself. After SpillStages the inner store holds
// every block written through such a stage, under the stage until its
// release, so that move references only stored blocks.
//
// A put in flight when it runs stores the blocks it kept itself: put keeps
// under mtx and then reads spilled, which SpillStages sets under mtx before it
// walks the stages' kept trees, so the walk or the put stores each block.
// Cost: one inner put per open keeping stage of its unsynced kept trees, each
// at most the stage's keep bound.
func (s *PendingStore) SpillStages(ctx context.Context) error {
	// Stop keeping, and take the open keeping stages.
	s.mtx.Lock()
	s.spilled.Store(true)
	stages := make([]*pendingStage, 0, len(s.stages))
	for p := range s.stages {
		stages = append(stages, p)
	}
	s.mtx.Unlock()

	// Store their kept trees, each under its own stage.
	var first error
	for _, p := range stages {
		if err := p.storeUnsynced(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// OpenDirectStage opens a non-keeping stage over the inner store so early
// drains from an outer BufferedStore persist straight to the inner stage while
// reads still see kept blocks in PendingStore. The inner stage opens lazily on
// the first early drain so normal commits that stay within BufferedStore open
// no inner stage.
func (s *PendingStore) OpenDirectStage(ctx context.Context) (StoreOps, func(), error) {
	lazy := &lazyStage{StoreOps: s.StoreOps}
	ps := &pendingStage{PendingStore: s, stage: lazy, keep: false}
	return ps, func() {
		ps.released.Store(true)
		lazy.end()
	}, nil
}

// OpenOverflowStage returns a stage of the inner store for the puts past the
// bound, as OpenStage does, but holds none of the kept blocks it puts
// against Sweep. It suits a writer that passes Sweep every tree it still
// needs and can compute the others again: a kept page it replaced leaves
// memory at the next sweep, not at the release, and only the stored ones
// wait for the stage. The inner stage opens on the first put past the bound,
// before that put writes, so a writer whose puts fit opens none.
func (s *PendingStore) OpenOverflowStage() *OverflowStage {
	lazy := &lazyStage{StoreOps: s.StoreOps}
	return &OverflowStage{pendingStage: &pendingStage{PendingStore: s, stage: lazy, keep: true}, lazy: lazy}
}

// ReleaseRoots forwards staging release to the inner store.
func (s *PendingStore) ReleaseRoots(ctx context.Context, refs []*BlockRef) error {
	return ReleaseRoots(ctx, s.StoreOps, refs)
}

// MarkRootsComplete forwards completion proofs to the inner store.
func (s *PendingStore) MarkRootsComplete(ctx context.Context, roots []*BlockRef) error {
	return MarkRootsComplete(ctx, s.StoreOps, roots)
}

// RootsComplete forwards completion reads to the inner store.
func (s *PendingStore) RootsComplete(ctx context.Context, roots []*BlockRef) ([]bool, error) {
	if !s.HoldsRoots() {
		return nil, errors.New("pending store: inner store holds no roots")
	}
	return RootsComplete(ctx, s.StoreOps, roots)
}

// HeldRoots reports for each block whether a root move requiring it held would
// accept it now. A kept block is not stored yet, and the move that reaches it
// stores it, so it counts as held when every stored block its kept tree
// reaches is held. The inner store answers for those in one read.
func (s *PendingStore) HeldRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	// Find the stored blocks each ref's kept tree reaches.
	var ask []*BlockRef
	at := make(map[pendingKey]int)
	needs := make([][]int, len(refs))
	s.mtx.RLock()
	for i, ref := range refs {
		walk := []*BlockRef{ref}
		seen := make(map[pendingKey]struct{})
		for len(walk) != 0 {
			next := walk[len(walk)-1]
			walk = walk[:len(walk)-1]
			key := pendingKeyOf(next)
			if _, ok := seen[key]; ok || next.GetEmpty() {
				continue
			}
			seen[key] = struct{}{}
			if e := s.kept[key]; e != nil {
				walk = append(walk, e.Refs...)
				walk = append(walk, e.HeldRefs...)
				continue
			}
			j, ok := at[key]
			if !ok {
				j = len(ask)
				at[key] = j
				ask = append(ask, next)
			}
			needs[i] = append(needs[i], j)
		}
	}
	s.mtx.RUnlock()

	// Hold a ref when the inner store holds every stored block it reaches.
	stored, err := HeldRoots(ctx, s.StoreOps, ask)
	if err != nil {
		return nil, err
	}
	held := make([]bool, len(refs))
	for i, need := range needs {
		held[i] = !slices.ContainsFunc(need, func(j int) bool { return !stored[j] })
	}
	return held, nil
}

// HoldCompleteRoots reports no proofs: a PendingStore is not a stage. Its
// stages hold proved roots through the inner stage.
func (s *PendingStore) HoldCompleteRoots(_ context.Context, refs []*BlockRef) ([]bool, error) {
	return make([]bool, len(refs)), nil
}

// _ is a type assertion
var (
	_ StoreOps    = (*PendingStore)(nil)
	_ LeasedRoots = (*PendingStore)(nil)
	_ RootProofs  = (*PendingStore)(nil)
	_ CopySource  = (*PendingStore)(nil)
	_ KeepsBlocks = (*PendingStore)(nil)
	_ StoreOps    = pendingReads{}
)
