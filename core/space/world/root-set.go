package space_world

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// rootSet is a named root that holds a list of roots as a chain of HeldRoots
// blocks, moved only through setRootSets and appendRoots with the block it held
// as Previous.
//
// The cursor, pending and checkpoint roots are World histories: each holds
// every World it was moved onto since a checkpoint last covered them, since a
// kept World references stored pages that only an earlier World of the history
// may hold, and moving the root onto the newest World alone would leave those
// pages held by nothing. A trim releases a World once no position or candidate
// the adapter still keeps is that World. The replay payloads root holds the
// payloads of the operations the Space's state holds above its checkpoint,
// applied or not, and of the queued ones (see payload-hold.go).
//
// Invariants, which the Volume's collector relies on to free nothing live:
//
//  1. roots is what the stored root's block lists once the adapter's queued
//     root moves land: it changes only after the move that stores the new
//     block lands or queues, every other move of the adapter lands the queue
//     first, and a dropped queued move makes the next rootMtx holder read the
//     sets again before it builds a move. It is read from the stored block at
//     open before any move, so a move after a restart keeps every root the
//     stored block lists unless the caller drops it. An open that cannot read
//     the block fails rather than start from an empty set.
//  2. A move records a set's old block as Previous, so one that another writer
//     moved first fails and changes nothing.
//  3. A move's new block lands in the same Land as the release of the old one,
//     so a root both reference nets its new holder and its lost one in the same
//     netting slice and is never at zero between them.
//  4. A root a move adds is held until that Land by what put it: the kept pages
//     the swap stores, a replay stage epoch, a pin, an open stage, or another
//     root. A queued admission move keeps its writer's stage, its overflow
//     stage and its kept pages until it lands, as rootMoveQueue describes.
//  5. A set whose roots stay is not moved because the stored block already
//     holds them. A set that holds none releases its name and forgets its
//     roots, so the next move holds only what its caller supplies.
//  6. A move back onto a block the set left is a root moved onto a stored
//     block, which sets the Volume's hold mark when that block is at zero, so
//     no free takes a child before the block's re-hold nets.
type rootSet struct {
	// name is the named root.
	name string
	// roots are the roots the named root holds, oldest first. Guarded by the
	// adapter's rootMtx.
	roots []*block.BlockRef
	// links is the number of blocks in the Prev chain the named root holds.
	// Guarded by the adapter's rootMtx.
	links int
	// keys holds the key of each of roots, so a membership check costs the
	// same however many roots the set holds. Guarded by the adapter's rootMtx.
	keys map[block.RefKey]struct{}
	// addSeq numbers addRoot calls on this set so a trim gathered earlier
	// keeps a deterministic root that was re-added before the trim runs.
	// Guarded by the adapter's rootMtx.
	addSeq uint64
	// addedAt records the addSeq at which each held root was last added to
	// this set. Guarded by the adapter's rootMtx.
	addedAt map[block.RefKey]uint64
}

// maxRootLinks bounds the Prev chain appendRoots grows. Releasing a chain
// frees one block per link, and the collector's cascade yields to each
// waiting writer, so a long chain keeps the roots it drops held through many
// passes under write load. An append at the bound rewrites the set as one
// block, which costs the whole set once per maxRootLinks appends.
const maxRootLinks = 16

// holds reports whether the set holds root. The caller holds rootMtx.
func (h *rootSet) holds(root *block.BlockRef) bool {
	_, ok := h.keys[root.Key()]
	return ok
}

// touch records a new addRoot of root on h so any trim plan gathered earlier
// keeps root in h. The caller holds rootMtx.
func (h *rootSet) touch(root *block.BlockRef) {
	if root.GetEmpty() {
		return
	}
	if h.addedAt == nil {
		h.addedAt = make(map[block.RefKey]uint64, len(h.roots))
	}
	h.addSeq++
	h.addedAt[root.Key()] = h.addSeq
}

// set records roots, held through a chain of links blocks, as the roots h
// holds. The caller holds rootMtx.
func (h *rootSet) set(roots []*block.BlockRef, links int) {
	// Replace the root list and rebuild keys in place while preserving addSeq stamps.
	h.roots, h.links = roots, links
	if h.keys == nil {
		h.keys = make(map[block.RefKey]struct{}, len(roots))
	} else {
		clear(h.keys)
	}
	for _, root := range roots {
		h.keys[root.Key()] = struct{}{}
	}
	for key := range h.addedAt {
		if _, ok := h.keys[key]; !ok {
			delete(h.addedAt, key)
		}
	}
}

// peerHeld reports whether h's blocks declare the roots they hold that the
// store lacks as held by peers (block.PutBatchEntry.PeerHeld), so such a root
// leaves the collector's settle front unchanged rather than holding its flip
// until a put stores it. Only the replay payloads root declares it: a payload
// this device writes is stored by its stage or by the append that names it
// (holdAdmitted requires it held, which a freeing Volume enforces), so a
// payload the store lacks when the set names it is another device's, which a
// replay fetches from the peers or a local write of the same payload stores
// (payload-hold.go invariant 8). The histories hold Worlds this device builds,
// which a later put may still store.
func (h *rootSet) peerHeld() bool {
	return h.name == RootReplayPayloads
}

// history reports whether h is one of the World histories, whose moves keep the
// promise of block.NamedRoot.History: a trim releases a World only in the move
// that holds every live World, and a World applied since builds on one of those.
// The payloads and the imported roots leave their sets on their own.
func (h *rootSet) history() bool {
	return h.name == RootReplayCursor || h.name == RootPending || h.name == RootCheckpoint
}

// entry returns the block that holds msg, which lists refs, declaring its
// absent roots held by peers when h does.
func (h *rootSet) entry(msg *HeldRoots, refs []*block.BlockRef) (*block.PutBatchEntry, error) {
	entry, err := refsEntry(msg, refs)
	if err != nil {
		return nil, err
	}
	entry.PeerHeld = h.peerHeld()
	return entry, nil
}

// releases reports whether the set holds a root keep does not report. The
// caller holds rootMtx.
func (h *rootSet) releases(keep func(*block.BlockRef) bool) bool {
	return slices.ContainsFunc(h.roots, func(r *block.BlockRef) bool { return !keep(r) })
}

// addRoot adds root to h and moves h's named root onto the new list, with
// entries stored in the same change. The caller holds rootMtx.
func (a *Adapter) addRoot(ctx context.Context, h *rootSet, root *block.BlockRef, entries ...*block.PutBatchEntry) error {
	// Append root when absent and move the named root set.
	roots := h.roots
	if !root.GetEmpty() && !h.holds(root) {
		roots = append(slices.Clone(h.roots), root.Clone())
	}
	if err := a.setRootSets(ctx, []*rootSet{h}, [][]*block.BlockRef{roots}, entries); err != nil {
		return err
	}

	// Stamp root so an earlier gathered trim cannot drop a re-added ref.
	h.touch(root)
	return nil
}

// held returns the Worlds of h that keep reports, followed by the live
// Worlds it holds in place of the ones it releases. The caller holds
// rootMtx.
func (h *rootSet) held(keep func(*block.BlockRef) bool, live []*block.BlockRef) []*block.BlockRef {
	roots := slices.DeleteFunc(slices.Clone(h.roots), func(r *block.BlockRef) bool { return !keep(r) })
	for _, root := range live {
		roots = append(roots, root.Clone())
	}
	return dedupRefs(roots)
}

// setRootSets moves each set of hs onto the roots of the same index of next,
// and roots onto their refs, in one root move with entries, so either every
// move lands or none does. A set whose roots stay is not moved. The caller
// holds rootMtx.
func (a *Adapter) setRootSets(ctx context.Context, hs []*rootSet, next [][]*block.BlockRef, entries []*block.PutBatchEntry, roots ...block.NamedRoot) error {
	// Encode each changed set as one block listing its roots, or release
	// its name when it holds none.
	for i, h := range hs {
		if slices.EqualFunc(next[i], h.roots, refEqual) {
			continue
		}
		if len(next[i]) == 0 {
			roots = append(roots, block.NamedRoot{Name: h.name})
			continue
		}
		entry, err := h.entry(&HeldRoots{Roots: next[i]}, next[i])
		if err != nil {
			return err
		}
		entries = append(entries, entry)
		roots = append(roots, block.NamedRoot{Name: h.name, Ref: entry.Ref, History: h.history()})
	}

	// Move them together, then record the roots each holds.
	if err := a.moveRootsLocked(ctx, entries, roots...); err != nil {
		return err
	}
	for i, h := range hs {
		if !slices.EqualFunc(next[i], h.roots, refEqual) {
			h.set(next[i], min(len(next[i]), 1))
		}
	}
	return nil
}

// appendRoots adds extra to h in one root move whose block lists extra and the
// block h's root holds now as its Prev, so an append writes and links the same
// however many roots h holds. A chain at maxRootLinks is first rewritten as one
// block by compactRoots. The new block holds the earlier one from the move
// that takes the root off it. A root of extra that h holds already, or that
// extra repeats or leaves empty, is left out: by invariant 1 the stored chain
// references it already, so leaving it out keeps the same roots held. With
// requireHeld it appends a held root again while only memory has its block, as
// when another device's operation named it first, so the move stores the block.
// requireHeld refuses the move with block.ErrRootNotHeld when a stored root of
// extra is not held now, as block.NamedRoot.RequireHeld describes; the roots h
// holds and extra does not name are never checked again, so a root whose block
// the store lost does not refuse every later append. A caller that queues no
// move first lands the queued moves that hold a root of extra, as settleHeld
// describes. The caller holds rootMtx.
func (a *Adapter) appendRoots(ctx context.Context, h *rootSet, extra []*block.BlockRef, requireHeld bool) error {
	// Land the queued moves that hold a root of extra.
	if err := a.settleHeld(ctx, h, extra); err != nil {
		return err
	}

	// Add only the roots h does not hold yet, and those a local writer must
	// still store.
	extra = slices.DeleteFunc(dedupRefs(extra), func(root *block.BlockRef) bool {
		return h.holds(root) && (!requireHeld || !a.pages.Unstored(root))
	})
	if len(extra) == 0 {
		return nil
	}

	// Rewrite a set whose chain reached the bound as one block first.
	if h.links >= maxRootLinks {
		if err := a.compactRoots(ctx, h); err != nil {
			return err
		}
	}
	return a.linkRoots(ctx, h, extra, requireHeld)
}

// linkRoots moves h's named root onto a new block that lists extra, which is not
// empty, and links the block the name holds now as its Prev. It always writes a
// block, so a flushed ctx also flushes every root move before it. The caller
// holds rootMtx and keeps the chain within maxRootLinks.
func (a *Adapter) linkRoots(ctx context.Context, h *rootSet, extra []*block.BlockRef, requireHeld bool) error {
	// Record the new roots and the block they extend.
	prev := a.held[h.name]
	refs := slices.Clone(extra)
	if !prev.GetEmpty() {
		refs = append(refs, prev)
	}
	entry, err := h.entry(&HeldRoots{Roots: extra, Prev: prev}, refs)
	if err != nil {
		return err
	}

	// Move the root onto it, then record the roots it holds.
	if err := a.moveRootsLocked(ctx, []*block.PutBatchEntry{entry}, block.NamedRoot{Name: h.name, Ref: entry.Ref, RequireHeld: requireHeld}); err != nil {
		return err
	}
	extra = slices.DeleteFunc(extra, h.holds)
	h.roots, h.links = slices.Concat(h.roots, extra), h.links+1
	if h.keys == nil {
		h.keys = make(map[block.RefKey]struct{}, len(extra))
	}
	for _, root := range extra {
		h.keys[root.Key()] = struct{}{}
	}
	return nil
}

// compactRoots moves h's named root onto one block listing the roots h holds,
// so the chain it held releases in the same Land. The move requires nothing
// held: the name holds every one of those roots until the move, and the new
// block holds them from it, so the compaction holds the same set, a root whose
// block the store lost included. The caller holds rootMtx.
func (a *Adapter) compactRoots(ctx context.Context, h *rootSet) error {
	// Encode the set as one block and move the name onto it.
	entry, err := h.entry(&HeldRoots{Roots: h.roots}, h.roots)
	if err != nil {
		return err
	}
	if err := a.moveRootsLocked(ctx, []*block.PutBatchEntry{entry}, block.NamedRoot{Name: h.name, Ref: entry.Ref}); err != nil {
		return err
	}
	h.links = 1
	return nil
}

// readRootSet reads the roots h's named root holds, following each block's
// Prev to the earlier blocks an append extended. The caller holds rootMtx.
func (a *Adapter) readRootSet(ctx context.Context, h *rootSet) error {
	// Read each block of the chain, newest first.
	var chain [][]*block.BlockRef
	for ref := a.held[h.name]; !ref.GetEmpty(); {
		data, err := a.readRootBlock(ctx, h.name, ref)
		if err != nil {
			return err
		}
		msg := &HeldRoots{}
		if err := msg.UnmarshalVT(data); err != nil {
			return err
		}
		chain = append(chain, msg.GetRoots())
		ref = msg.GetPrev()
	}

	// List the roots oldest first. A later block may name one again.
	var roots []*block.BlockRef
	for _, blk := range slices.Backward(chain) {
		roots = append(roots, blk...)
	}
	h.set(dedupRefs(roots), len(chain))
	return nil
}

// readRootBlock reads ref, a block the named root name holds directly or
// through a Prev chain, or nil for an empty ref. A block the store does not
// find is an error: the next move would record the root's block as Previous and
// release every root it holds, so the adapter stays closed until the block
// reads. The caller holds rootMtx.
func (a *Adapter) readRootBlock(ctx context.Context, name string, ref *block.BlockRef) ([]byte, error) {
	// Read nothing for a root that holds no block.
	if ref.GetEmpty() {
		return nil, nil
	}

	// Read the block, failing when the store does not find it.
	data, found, err := a.pages.GetBlock(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.Wrapf(block.ErrNotFound, "read %s root block %s", name, ref.MarshalString())
	}
	return data, nil
}
