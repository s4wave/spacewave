package packcopy

import (
	"cmp"
	"maps"
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// minPlaceBytes is the least a copy lets read blocks wait for an earlier
// block before it places them out of order. Tests lower it to force spills.
var minPlaceBytes = 16 << 20

// placeOrder places read blocks in the order the walk popped them, not the
// order their reads returned, and holds each proof until every block popped
// before it is placed.
//
// Pop order is the walk's depth first order. A batched walk serves local hits
// at once and remote misses a batch later, in the remote store's offset
// order, so placing blocks as they arrive splits each subtree across packs by
// which store held its blocks. Placing by pop order keeps a subtree in the
// packs its walk filled whatever store served it.
//
// A batched walk pops a batch of siblings before any of their children, so pop
// order alone still parts each block from its subtree. A block with refs
// therefore rides with its first child: it waits on its node and enters the
// batch just before the first child placed, ancestors first. A block none of
// whose children wrote anything enters once every block popped before its
// node finished is placed, just before the proofs made then.
//
// A proof says its block and every block under it are durable. Every block
// under a block was popped before the block finished, so its pop sequence is
// below the pop count at that moment, and a riding block entered the batch by
// its finish, before any proof that relies on it was made. A proof released once every sequence
// below that count is placed is true when the batch holding the last of them
// is durable, which is what takeFlush assumes. Proofs release in the order
// they were made, so a parent never commits before a child it relies on.
//
// Cost: one map entry per block read but not yet placed, one slice entry per
// proof not yet released, and no reads or writes. Waiting and riding blocks
// are bounded by limit bytes: past it the waiting blocks are placed out of
// order, which costs locality only, since proofs still wait for the lowest
// unplaced sequence. A spill places blocks but does not move that sequence, so
// a batched walk then reads its remote misses before it pops more. It also
// does so once maxWaiting slots wait, because a block the target holds adds no
// bytes. Otherwise the slots, proofs and nodes behind one missing block would
// grow with the graph.
//
// Releasing a proof as soon as it is made would commit it with a block under it
// still waiting for its place; TestCopyPlacementFailAndSpill and the proof
// commit check in its harness catch that.
type placeOrder struct {
	// next is the sequence the next popped block takes.
	next uint64
	// low is the lowest sequence not yet placed: every one below it is.
	low uint64
	// slots holds the resolved sequences at or above low.
	slots map[uint64]placeSlot
	// bytes is the size of the blocks slots hold unplaced and the blocks
	// riding on their nodes.
	bytes int
	// peakBytes is the highest value bytes reached during the copy.
	peakBytes int
	// limit bounds bytes.
	limit int
	// spilled is set when blocks were placed ahead of an unread one, until a
	// batched walk has read its remote misses.
	spilled bool
	// proofs holds the proofs not yet released, oldest first.
	proofs []heldProof
	// rides holds the finished nodes that may still ride, oldest first,
	// each placed by the time low reaches its need.
	rides []heldRide
	// riding holds every node whose block rides, so a spill can place them.
	riding map[*node]struct{}
}

// heldRide is a finished node whose block may still ride, waiting for the
// blocks popped before it finished.
type heldRide struct {
	// node is the finished node.
	node *node
	// need is the pop count when the node finished.
	need uint64
}

// placeSlot is one resolved sequence at or above placeOrder.low.
type placeSlot struct {
	// node is the block's node, whose under chain rides in before it.
	node *node
	// entry is the block to place, nil for a hole, a block the target holds
	// or a block riding with its first child, which resolve their sequence
	// without a block.
	entry *block.PutBatchEntry
	// size is entry's pack bytes.
	size int
	// placed is set once a spill placed entry ahead of its turn.
	placed bool
}

// heldProof is a proof waiting for the blocks popped before it.
type heldProof struct {
	// ref is the proven block.
	ref *block.BlockRef
	// need is the pop count when the block was proven: the proof releases
	// once low reaches it.
	need uint64
}

// pop gives a node the next sequence as the walk takes it from the queue.
func (c *copier) pop(n *node) {
	n.seq = c.order.next
	c.order.next++
}

// place resolves a popped node: entry is its block to write, or nil when the
// node writes nothing. A block with refs rides on its node until its first
// child is placed. Blocks and proofs go to the batch once every earlier node
// is resolved.
func (c *copier) place(n *node, entry *block.PutBatchEntry, size int) {
	// Resolve the sequence, keeping a block with refs on its node.
	o := &c.order
	if o.slots == nil {
		o.slots = make(map[uint64]placeSlot)
	}
	if entry != nil {
		o.bytes += size
		o.peakBytes = max(o.peakBytes, o.bytes)
		if len(entry.Refs) != 0 {
			if o.riding == nil {
				o.riding = make(map[*node]struct{})
			}
			n.ride, n.rideSize = entry, size
			o.riding[n] = struct{}{}
			entry, size = nil, 0
		}
	}
	o.slots[n.seq] = placeSlot{node: n, entry: entry, size: size}

	// Place what no earlier read holds back.
	c.advance()
	if o.bytes > o.limit {
		c.spill()
	}
}

// advance places the resolved blocks at low in order and releases the proofs
// that no longer wait on an unplaced block.
func (c *copier) advance() {
	o := &c.order
	for {
		c.releaseProofs()
		slot, ok := o.slots[o.low]
		if !ok {
			return
		}
		delete(o.slots, o.low)
		o.low++
		if slot.entry != nil && !slot.placed {
			c.placeEntry(slot)
		}
		slot.node.under = nil
	}
}

// placeEntry adds a slot's block to the batch, after the blocks riding on the
// nodes above it.
func (c *copier) placeEntry(slot placeSlot) {
	c.placeRide(slot.node.under)
	c.order.bytes -= slot.size
	c.addEntry(slot.entry, slot.size)
}

// placeRide adds the blocks riding on n and the nodes above it to the batch,
// the topmost first.
func (c *copier) placeRide(n *node) {
	// Collect the riding chain from n up.
	var chain []*node
	for ; n != nil && n.ride != nil; n = n.under {
		chain = append(chain, n)
	}

	// Place it top down.
	for _, r := range slices.Backward(chain) {
		c.order.bytes -= r.rideSize
		c.addEntry(r.ride, r.rideSize)
		r.ride, r.rideSize = nil, 0
		delete(c.order.riding, r)
	}
}

// releaseProofs moves the proofs whose blocks are all placed to the batch,
// first placing the finished blocks that still ride and that those proofs
// may rely on.
func (c *copier) releaseProofs() {
	// Place the rides due by now.
	o := &c.order
	r := 0
	for r < len(o.rides) && o.rides[r].need <= o.low {
		c.placeRide(o.rides[r].node)
		o.rides[r] = heldRide{}
		r++
	}
	o.rides = o.rides[r:]

	// Release the proofs due by now.
	i := 0
	for i < len(o.proofs) && o.proofs[i].need <= o.low {
		c.proofs = append(c.proofs, o.proofs[i].ref)
		o.proofs[i] = heldProof{}
		i++
	}
	o.proofs = o.proofs[i:]
}

// spill places every waiting and riding block now, in sequence order, ahead
// of the earlier blocks still being read. Their slots stay until low passes
// them, so proofs still wait for those reads.
func (c *copier) spill() {
	// Place the waiting blocks in sequence order.
	o := &c.order
	o.spilled = true
	seqs := make([]uint64, 0, len(o.slots))
	for seq, slot := range o.slots {
		if slot.entry != nil && !slot.placed {
			seqs = append(seqs, seq)
		}
	}
	slices.Sort(seqs)
	for _, seq := range seqs {
		slot := o.slots[seq]
		c.placeEntry(slot)
		slot.placed = true
		o.slots[seq] = slot
	}

	// Place the blocks still riding, finished or not. Their proofs still
	// wait.
	riders := slices.SortedFunc(maps.Keys(o.riding), func(a, b *node) int { return cmp.Compare(a.seq, b.seq) })
	for _, n := range riders {
		c.placeRide(n)
	}
	o.rides = nil
}

// finishRide queues a finished node whose block still rides, to be placed
// once every block popped before now is.
func (c *copier) finishRide(n *node) {
	if n.ride != nil {
		c.order.rides = append(c.order.rides, heldRide{node: n, need: c.order.next})
	}
}

// placeFull reports whether the blocks waiting for an earlier read reached
// the limit, spilled or not, or maxWaiting of them wait, so a batched walk with
// remote misses pending reads them before popping more. The count bounds blocks
// that add no bytes, such as those the target holds.
func (c *copier) placeFull() bool {
	return c.order.spilled || c.order.bytes >= c.order.limit || len(c.order.slots) >= maxWaiting
}
