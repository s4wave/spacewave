package block

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/pkg/errors"
)

// graphBatchReads is how many batch reads a graph walk keeps in flight. A
// batch frees its slot only once its last block lands, so a few keep the walk
// reading while one batch waits on its slowest block.
const graphBatchReads = 4

// graphWindowBlocks is the most blocks a graph walk keeps in flight, and
// graphBatchBlocks the most one batch reads, when the caller asks for
// DefaultGraphCopyReads or more. A source that reads a batch in range reads
// serves thousands of small leaves from one request, so the window widens past
// the reads that bound a peer source, and the held bytes bound its memory.
const (
	graphWindowBlocks = 8192
	graphBatchBlocks  = graphWindowBlocks / graphBatchReads
)

// DefaultGraphCopyHeldBytes is the bytes a graph copy holds, read from its
// source and not yet written, before it starts another batch read when the
// caller sets none. A copy holds a block until the blocks under it are
// written, so the budget bounds the memory of a copy of large blocks.
const DefaultGraphCopyHeldBytes = 64 << 20

// DefaultGraphWalkHeldBytes is the bytes a graph walk holds, read from its
// source and not yet visited, before it starts another batch read when the
// caller sets none. A walk releases each block at its visit, so it holds less
// than a copy and takes a wider budget.
const DefaultGraphWalkHeldBytes = 256 << 20

// graphReader reads the queued blocks of a graph walk in batches: at most
// slots batches in flight, each of at most size blocks. Two limits bound the
// walk, and neither is the other's:
//
// A store that answers a batch one block at a time reads at most each of its
// blocks at once, whatever the batch size, so the walk reads no more blocks at
// once from a peer than its reads, as it did one block per read.
//
// The bytes read and not yet released bound the memory: fill starts a batch
// only while they are under the budget, so a source that reads a batch in
// range reads fills the window with small blocks, and a source of large blocks
// holds no more than the budget plus the batches in flight. The block sizes of
// a batch are not known before it is read, so each batch asks for no more
// blocks than the blocks read so far say the budget has room for.
//
// Only the walk's goroutine calls fill, next, release and close.
type graphReader[N any] struct {
	// src is the store the walk reads.
	src StoreOps
	// ref returns the block ref of a queued node.
	ref func(N) *BlockRef
	// size is the most blocks one batch reads.
	size int
	// slots is the most batches in flight: graphBatchReads, or reads when
	// fewer, so a walk of one read at a time reads one block at a time.
	slots int
	// each is the most single block reads a batch keeps in flight on a store
	// without batch reads: the share of reads of one batch slot.
	each int
	// budget is the bytes read and not released at which fill stops starting
	// batches.
	budget int64
	// results receives each block read and the end of each batch. Its buffer
	// holds every send of the batches in flight, so a batch never waits on
	// the walk.
	results chan graphRead[N]
	// batches counts the batches in flight.
	batches int
	// held counts the bytes of blocks read and not yet released.
	held atomic.Int64
	// pending counts the blocks of the batches in flight not yet read, whose
	// bytes the budget reserves at the average block size.
	pending atomic.Int64
	// readBlocks and readBytes count every block read and its bytes, for the
	// average block size that sizes a batch.
	readBlocks, readBytes atomic.Int64
}

// graphRead is one block a graphReader read, or the end of a batch.
type graphRead[N any] struct {
	// node is the queued node the block was read for.
	node N
	// stored is the block with its refs.
	stored *StoredBlock
	// held is the bytes the block adds to the reader's held bytes, which the
	// walk returns with release when it drops the block.
	held int64
	// err is the block's read error, wrapped with its ref, or the batch's
	// failure at its end.
	err error
	// end marks the end of a batch.
	end bool
}

// newGraphReader returns a reader of src keeping reads blocks in flight and
// at most maxHeldBytes of them held. Zero reads selects DefaultGraphCopyReads,
// and zero maxHeldBytes selects DefaultGraphCopyHeldBytes.
//
// A caller that asks for DefaultGraphCopyReads or more gets the wider window of
// graphWindowBlocks blocks, with the single block reads of a batch still
// bounded by its share of reads. A caller that asks for fewer reads keeps
// exactly that many blocks in flight.
func newGraphReader[N any](src StoreOps, reads int, maxHeldBytes int64, ref func(N) *BlockRef) *graphReader[N] {
	// Fill the defaults for reads and the budget.
	if reads <= 0 {
		reads = DefaultGraphCopyReads
	}
	if maxHeldBytes <= 0 {
		maxHeldBytes = DefaultGraphCopyHeldBytes
	}

	// Split reads into the single reads of a batch, and widen the batch for a
	// caller that asks for the default reads or more.
	slots := min(graphBatchReads, reads)
	each := reads / slots
	size := each
	if reads >= DefaultGraphCopyReads {
		size = max(each, graphBatchBlocks)
	}
	return &graphReader[N]{
		src:     src,
		ref:     ref,
		size:    size,
		slots:   slots,
		each:    each,
		budget:  maxHeldBytes,
		results: make(chan graphRead[N], slots*(size+1)),
	}
}

// fill starts a batch read of the nodes at the end of queue while a slot is
// free and the held bytes are under the budget, so the walk keeps its depth
// first order, and returns what remains. It starts a batch when none is in
// flight whatever the held bytes, so a block larger than the budget, or
// blocks a copy holds for the blocks under them, never stop the walk.
func (r *graphReader[N]) fill(ctx context.Context, queue []N) []N {
	for r.batches < r.slots && len(queue) != 0 {
		room := r.room()
		if r.batches != 0 && room <= 0 {
			break
		}
		n := min(r.batchBlocks(room), len(queue))
		batch := slices.Clone(queue[len(queue)-n:])
		queue = queue[:len(queue)-n]
		r.batches++
		r.pending.Add(int64(n))
		go r.read(ctx, batch)
	}
	return queue
}

// avgBlock returns the average bytes of the blocks read so far, or zero before
// a block was read.
func (r *graphReader[N]) avgBlock() int64 {
	blocks := r.readBlocks.Load()
	if blocks == 0 {
		return 0
	}
	return max(1, r.readBytes.Load()/blocks)
}

// room returns the bytes the budget has left: what it holds, less the held
// bytes and the bytes the batches in flight reserve at the average block size.
func (r *graphReader[N]) room() int64 {
	return r.budget - r.held.Load() - r.pending.Load()*r.avgBlock()
}

// batchBlocks returns how many blocks the next batch reads given the room
// under the budget: at most size, and no more than the room holds at the
// average size of the blocks read so far, shared by the free slots. Until a
// block was read it returns one, to learn the size.
func (r *graphReader[N]) batchBlocks(room int64) int {
	// Read one block to learn the block size before reading more.
	avg := r.avgBlock()
	if avg == 0 {
		return 1
	}

	// Share the room among the batches about to start.
	share := max(0, room) / avg / int64(r.slots-r.batches)
	return int(max(1, min(int64(r.size), share)))
}

// read reads batch from src and sends each block, then the batch's end.
func (r *graphReader[N]) read(ctx context.Context, batch []N) {
	// Collect each node's block ref.
	refs := make([]*BlockRef, len(batch))
	for i, node := range batch {
		refs[i] = r.ref(node)
	}

	// Read the batch, marked as a walk of every subtree it reaches, and hold
	// each block until the walk releases it.
	ctx = WithSubtreeRead(withEachReads(ctx, min(r.each, len(refs))))
	var delivered int64
	err := GetStoredBlockBatch(ctx, r.src, refs, func(i int, stored *StoredBlock, err error) error {
		// Hold the block's bytes, and count them in the average block size.
		res := graphRead[N]{node: batch[i], stored: stored, err: graphBlockErr(refs[i], stored, err)}
		if res.err == nil {
			res.held = int64(len(stored.Data))
			r.readBytes.Add(res.held)
			r.readBlocks.Add(1)
			r.held.Add(res.held)
		}

		// Release the block's reservation and send it to the walk.
		delivered++
		r.pending.Add(-1)
		r.results <- res
		return nil
	})

	// Return the reservation of blocks the batch never delivered.
	r.pending.Add(delivered - int64(len(batch)))
	r.results <- graphRead[N]{err: err, end: true}
}

// next returns the next block read or batch end, or false when no batch is in
// flight.
func (r *graphReader[N]) next() (graphRead[N], bool) {
	if r.batches == 0 {
		return graphRead[N]{}, false
	}
	res := <-r.results
	if res.end {
		r.batches--
	}
	return res, true
}

// release drops n bytes a block read held, as its res.held reports, once the
// walk no longer holds the block, so fill may start more batches.
func (r *graphReader[N]) release(n int64) {
	r.held.Add(-n)
}

// close waits for the batches in flight, whose context the walk ended.
func (r *graphReader[N]) close() {
	for r.batches != 0 {
		r.next()
	}
}

// graphBlockErr returns the error of a walk's read of ref: the read's err, or
// ErrNotFound for a missing block and ErrRefsUnknown for a block held without
// its refs, wrapped with the block ref.
func graphBlockErr(ref *BlockRef, stored *StoredBlock, err error) error {
	if err == nil && stored == nil {
		err = NotFoundError(ref)
	}
	if err == nil && !stored.RefsSource.Recorded() {
		err = ErrRefsUnknown
	}

	// Include the ref only on failure: encoding it costs more than the
	// read.
	if err == nil {
		return nil
	}
	return errors.Wrap(err, ref.MarshalString())
}
