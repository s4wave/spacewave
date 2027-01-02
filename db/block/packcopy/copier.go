// Package packcopy copies what a set of roots reaches into a pack store.
//
// A copy reads each block once, parents first, follows the refs stored with
// it, and fills whole packs. It never decodes a block. A source that holds a
// block without its refs passes it to the next source, which may know them. A
// block no source can serve with its refs becomes a hole: the walk goes on,
// the hole goes on a list, and the blocks above it stay unproven until a later
// pass fills it.
//
// A proof says a block and everything under it are durable in the target.
// Proofs commit only after the packs that hold their blocks, so a copy killed
// at any point resumes from its proofs with none running ahead of the data.
package packcopy

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
)

// DefaultReads is the number of block reads a copy keeps in flight when the
// options set none. A source's own connection limit decides how many run at
// once, and the rest wait there.
const DefaultReads = 32

const (
	// localBatchMax bounds how many nodes one local-source batch pops from the
	// DFS stack at once so local hits expand their children quickly.
	localBatchMax = 256
	// remoteBatchMax bounds how many remote misses accumulate before one
	// batched read merges their pack extents into range GETs.
	remoteBatchMax = 4096
)

// Reasons a block is a hole, as the holes list records them.
const (
	// ReasonMissing is a block no source holds.
	ReasonMissing = "missing"
	// ReasonCorrupt is a block whose bytes fail their hash in every source
	// that held it.
	ReasonCorrupt = "corrupt"
	// ReasonRefsUnknown is a block every source that held it served without
	// its refs. Copying it as a leaf would hide its children.
	ReasonRefsUnknown = "refs-unknown"
	// ReasonError is a block whose reads failed.
	ReasonError = "error"
)

// Source is a store a copy reads blocks from.
type Source interface {
	// GetStoredBlock returns the block with its refs, or nil when the
	// source does not hold it.
	GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error)
}

// Target is the pack store a copy writes to. PackStore implements it.
type Target interface {
	Source
	// LocateBlocks reports, for each ref, whether the target's index places
	// it in a pack.
	LocateBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error)
	// GetBatchLimits returns the size of one pack.
	GetBatchLimits() block.BatchLimits
	// PutBlockBatch writes the batch as one durable pack.
	PutBlockBatch(ctx context.Context, batch []*block.PutBatchEntry) ([]bool, error)
}

// Result reports a copy.
type Result struct {
	// Read is the blocks read from the sources.
	Read uint64
	// ReadBytes is the size of those blocks.
	ReadBytes uint64
	// Held is the blocks the target already held, read for their refs.
	Held uint64
	// Written is the blocks written to durable packs.
	Written uint64
	// WrittenBytes is the size of those blocks.
	WrittenBytes uint64
	// Packs is the packs written.
	Packs uint64
	// Proven is the blocks proven by this run.
	Proven uint64
	// Holes counts the holes by reason.
	Holes map[string]uint64
	// Complete is set when every root is proven.
	Complete bool
}

// Copy copies what opts.Roots reach into opts.Target and returns what it did.
// A hole is not an error: Result.Complete stays false, and another pass with
// a source that holds the block finishes the copy.
//
// An error stops the walk where it stands. What was read is still written and
// proven, so the next run resumes from there. Copy returns only after every
// reader has returned and the last pack is durable.
func Copy(ctx context.Context, opts *Options) (*Result, error) {
	return newCopier(opts).run(ctx)
}

// newCopier constructs a copier sized from opts and the target's packs.
func newCopier(opts *Options) *copier {
	// Remove extra flush buffering when the caller bounds read-ahead.
	flushCap := 1
	if opts.ReadAheadBytes > 0 {
		flushCap = 0
	}

	// Size the walk from the options and the target's packs.
	c := &copier{
		opts:    opts,
		reads:   opts.Reads,
		uploads: opts.Uploads,
		limits:  opts.Target.GetBatchLimits(),
		nodes:   make(map[block.RefKey]*node),
		proving: make(map[block.RefKey]struct{}),
		flushes: make(chan *flush, flushCap),
		result:  Result{Holes: make(map[string]uint64)},
	}
	c.order.limit = max(int(c.limits.Bytes), minPlaceBytes)
	if opts.ReadAheadBytes > 0 {
		c.order.limit = opts.ReadAheadBytes
	}
	if c.reads <= 0 {
		c.reads = DefaultReads
	}
	if c.uploads <= 0 {
		c.uploads = max(c.limits.Workers, 1)
	}
	return c
}

// copier holds the state of one Copy call. Only the calling goroutine touches
// nodes, queue, batch and proofs. Readers report through results and the
// flusher works through flushes.
type copier struct {
	// opts configures the copy.
	opts *Options
	// reads is the number of reads kept in flight.
	reads int
	// uploads is the number of packs written at once.
	uploads int
	// limits is the size of one pack.
	limits block.BatchLimits

	// nodes holds the blocks being walked by ref identity, and the blocks a
	// hole sits under, which later parents must inherit. A proven block
	// leaves it.
	nodes map[block.RefKey]*node
	// queue holds blocks waiting for a read, popped last in first out so the
	// walk runs depth first and proves subtrees early.
	queue []*node
	// batch collects the next pack in read order, parents first.
	batch []*block.PutBatchEntry
	// batchBytes is the size of batch.
	batchBytes int
	// order places read blocks in pop order and holds proofs until the
	// blocks under them are placed.
	order placeOrder
	// proofs lists the released proofs since the last flush.
	proofs []*block.BlockRef

	// provingMtx guards proving.
	provingMtx sync.Mutex
	// proving holds the blocks proven but not yet committed, so a later
	// parent need not walk them again.
	proving map[block.RefKey]struct{}

	// flushes carries packs to the flusher, in order.
	flushes chan *flush
	// resultMtx guards result.
	resultMtx sync.Mutex
	// result is the counts so far.
	result Result
}

// node is one block of the walk.
type node struct {
	// ref is the block.
	ref *block.BlockRef
	// held is set when the target's index places the block.
	held bool
	// waiting counts children not yet done.
	waiting int
	// parents wait for this block.
	parents []*node
	// done is set once the block and its subtree are walked.
	done bool
	// holed is set when a hole sits at or under the block.
	holed bool
	// typ is the block's type for the Typer, nil when unknown. A type that
	// arrives before popped is set replaces nil.
	typ any
	// popped is set when the block leaves the queue.
	popped bool
	// seq is the block's place in pop order, set when it leaves the queue.
	seq uint64
	// ride is the block's pack entry while it waits for its first child to
	// be placed, as placeOrder describes, and rideSize its pack bytes.
	ride     *block.PutBatchEntry
	rideSize int
	// under is the block that first listed this one, whose ride enters the
	// batch before this block's entry. Cleared once this block is placed.
	under *node
}

// flush is one pack and the proofs it makes durable.
type flush struct {
	// batch is the pack's blocks, empty when the flush carries only proofs.
	batch []*block.PutBatchEntry
	// bytes is the size of batch.
	bytes int
	// proofs commit once batch and every earlier batch are durable.
	proofs []*block.BlockRef
	// uploaded receives the end of the pack's upload.
	uploaded chan error
}

// readResult is the end of one block read.
type readResult struct {
	// node is the block.
	node *node
	// stored is the block, nil for a hole.
	stored *block.StoredBlock
	// held is set when the target's index places the block, so it is not
	// written again.
	held bool
	// reason says why the block is a hole.
	reason string
	// kids holds the types of the block's children by ref identity.
	kids map[block.RefKey]any
	// err stops the walk: the block is neither read nor a hole.
	err error
}

// run walks the roots, then waits for the last pack.
func (c *copier) run(ctx context.Context) (*Result, error) {
	// Commit packs behind the walk. A stop still commits what was read, so
	// the flusher does not end with ctx, and a failed pack stops the walk.
	walkCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	flushed := make(chan error, 1)
	go func() {
		err := c.runFlusher(context.WithoutCancel(ctx), stop)
		flushed <- err
	}()

	// Walk, then hand over the rest. A pack smaller than full goes only here
	// and where maxWaiting proofs wait.
	// A stopped walk still writes the blocks it read; the proofs waiting on
	// unread blocks stay unreleased.
	err := c.walk(walkCtx)
	c.spill()
	c.flushes <- c.takeFlush()
	close(c.flushes)
	if ferr := <-flushed; ferr != nil {
		err = ferr
	}
	if err != nil {
		result := c.snapshot()
		return &result, err
	}

	// Report the roots' state from the proofs.
	proven, err := c.proven(ctx, c.opts.Roots)
	if err != nil {
		return nil, err
	}
	result := c.snapshot()
	result.Complete = !slices.Contains(proven, false)
	return &result, nil
}

// walk runs the reader pool until the queue drains or the walk stops. It
// returns only after every reader it started has returned.
func (c *copier) walk(ctx context.Context) error {
	// Seed the queue with the roots.
	roots := make([]*node, 0, len(c.opts.Roots))
	for _, ref := range c.opts.Roots {
		if ref.GetEmpty() {
			continue
		}
		key := ref.Key()
		if c.nodes[key] != nil {
			continue
		}
		n := &node{ref: ref}
		if c.opts.Typer != nil {
			n.typ = c.opts.Typer.RootType(ref)
		}
		c.nodes[key] = n
		roots = append(roots, n)
	}
	if _, err := c.enqueue(ctx, roots); err != nil {
		return err
	}

	// Use batched local-first + merged-range remote reads when any source
	// supports BatchSource.
	if hasBatchSource(c.opts.Sources) {
		return c.walkBatched(ctx)
	}

	// Read blocks depth first, handling one result at a time.
	results := make(chan readResult, c.reads)
	inFlight := 0
	var stop error
	for {
		// Fill the pool, unless the walk is stopping.
		if stop == nil {
			stop = context.Cause(ctx)
		}
		for stop == nil && inFlight < c.reads && len(c.queue) != 0 {
			n := c.queue[len(c.queue)-1]
			n.popped = true
			c.queue = c.queue[:len(c.queue)-1]
			c.pop(n)
			inFlight++
			go func() { results <- c.read(ctx, n) }()
		}
		if inFlight == 0 {
			return stop
		}

		// Handle one result. A read in flight when the walk stopped
		// still counts when it succeeded.
		res := <-results
		inFlight--
		if err := c.handle(ctx, res); err != nil && stop == nil {
			stop = err
		}
	}
}

// read finds a block in each source, then, with ReadTarget, in the target. A
// block the target's index places is not written again, whichever store
// served it. A block whose bytes fail their hash counts as absent from that
// store, so a later store can still serve it.
func (c *copier) read(ctx context.Context, n *node) readResult {
	// Try each source in order.
	res := readResult{node: n, reason: ReasonMissing}
	for _, src := range c.opts.Sources {
		stored, kids, reason, err := c.readTyped(ctx, src, n)
		if err != nil {
			return readResult{node: n, err: err}
		}
		if reason == "" {
			return readResult{node: n, stored: stored, held: n.held, kids: kids}
		}
		res.reason = worseReason(res.reason, reason)
	}

	// Read a block the target holds back from the target.
	if n.held && c.opts.ReadTarget {
		stored, kids, reason, err := c.readTyped(ctx, c.opts.Target, n)
		if err != nil {
			return readResult{node: n, err: err}
		}
		if reason == "" {
			return readResult{node: n, stored: stored, held: true, kids: kids}
		}
		res.reason = worseReason(res.reason, reason)
	}
	return res
}

// readTyped reads a block from one store and decodes it by the node's type.
func (c *copier) readTyped(ctx context.Context, src Source, n *node) (*block.StoredBlock, map[block.RefKey]any, string, error) {
	stored, reason, err := readFrom(ctx, src, n.ref)
	if err != nil || reason != "" {
		return nil, nil, reason, err
	}
	return typeBlock(ctx, c.opts.Typer, n.typ, n.ref, stored)
}

// readFrom reads and checks a block from one store, returning the reason the
// store cannot serve it. A block whose refs are unknown is returned for the
// caller to type. An error stops the walk: the run is over, or the read
// went over the budget. Any other failure is that store's.
func readFrom(ctx context.Context, src Source, ref *block.BlockRef) (*block.StoredBlock, string, error) {
	// Read the block, separating a stop from a failed read.
	stored, err := src.GetStoredBlock(ctx, ref)
	if ctx.Err() != nil {
		return nil, "", context.Cause(ctx)
	}
	if errors.Is(err, ErrBudget) || errors.Is(err, ErrSlowDown) {
		return nil, "", err
	}
	if block.IsNotAvailable(err) {
		return nil, ReasonMissing, nil
	}
	if errors.Is(err, block.ErrBlockCorrupt) {
		return nil, ReasonCorrupt, nil
	}
	if err != nil {
		if readErrorsLogged.Add(1) <= maxReadErrorsLogged {
			logrus.WithError(err).WithField("source", fmt.Sprintf("%T", src)).WithField("ref", ref.MarshalString()).Warn("block read failed")
		}
		return nil, ReasonError, nil
	}
	if stored == nil {
		return nil, ReasonMissing, nil
	}

	// Check the bytes, then the refs the walk follows. A Source need not
	// verify its reads: FrameStore serves frames from a file as written, so
	// the walk checks here what every source serves.
	if err := ref.VerifyData(stored.Data, false); err != nil {
		return nil, ReasonCorrupt, nil
	}
	return stored, "", nil
}

// maxReadErrorsLogged bounds the failed reads one run logs.
const maxReadErrorsLogged = 20

// readErrorsLogged counts the failed reads this run logged.
var readErrorsLogged atomic.Int64

// worseReason returns the reason that says more about a block no store could
// serve: a store that held it outranks one that did not, and a failed read,
// which leaves open what the store holds, outranks both.
func worseReason(a, b string) string {
	if a == ReasonMissing || b == ReasonError {
		return b
	}
	return a
}

// handle takes one read result into the walk.
func (c *copier) handle(ctx context.Context, res readResult) error {
	// A stopped read leaves the block and the blocks above it unproven.
	if res.err != nil {
		return res.err
	}

	// A hole marks the blocks above it.
	if res.stored == nil {
		c.place(res.node, nil, 0)
		res.node.holed = true
		c.count(func(r *Result) { r.Holes[res.reason]++ })
		if err := c.opts.Holes(res.node.ref, res.reason); err != nil {
			return err
		}
		c.finish(res.node)
		return nil
	}

	// Place the block in pop order, parents first. A pack never marks a
	// list and reads its refs back as listed, so recorded refs may be
	// declared known.
	if res.held {
		c.count(func(r *Result) { r.Held++ })
		c.place(res.node, nil, 0)
	} else {
		c.count(func(r *Result) {
			r.Read++
			r.ReadBytes += uint64(len(res.stored.Data))
		})
		entry := res.stored.PutBatchEntry(res.node.ref)
		entry.RefsKnown = res.stored.RefsSource.Recorded()
		c.place(res.node, entry, entryBytes(res.stored))
	}

	// Follow the refs.
	if err := c.expand(ctx, res.node, res.stored.Refs, res.kids); err != nil {
		return err
	}

	// Commit the proofs when many wait and no pack has filled to carry them.
	if len(c.proofs) >= maxWaiting {
		c.flushes <- c.takeFlush()
	}
	return nil
}

// maxWaiting is the most released proofs a copy holds before it commits them
// with whatever blocks the batch has, and the most blocks it lets wait behind a
// remote miss before it reads that miss. A walk over blocks the target holds but
// has no proof of writes nothing: no full pack would carry its proofs, and the
// blocks waiting have no size for placeOrder's limit to count, so both would
// grow with the graph. A walk that writes fills its packs first. Each commit
// this forces may write one pack smaller than full. Tests lower it.
var maxWaiting = 1 << 16

// addEntry appends a block of size pack bytes to the batch, first sending the
// batch when the block would overfill it.
func (c *copier) addEntry(entry *block.PutBatchEntry, size int) {
	// Send a full batch.
	if len(c.batch) != 0 && (int64(c.batchBytes+size) > c.limits.Bytes || (c.limits.Blocks != 0 && len(c.batch) >= c.limits.Blocks)) {
		c.flushes <- c.takeFlush()
	}

	// Hold the block for the next pack.
	c.batch = append(c.batch, entry)
	c.batchBytes += size
}

// entryOverhead bounds the bytes a pack spends on one block besides its data
// and refs: its index entry and the encoding around it.
const entryOverhead = 64

// entryBytes returns the bytes a block takes in a pack: its data, its refs and
// the entry around them.
func entryBytes(stored *block.StoredBlock) int {
	size := len(stored.Data) + entryOverhead
	for _, ref := range stored.Refs {
		size += ref.SizeVT()
	}
	return size
}

// takeFlush returns the batch and the released proofs so far. placeOrder
// releases a proof only once every block under it was added to this batch or
// an earlier one, or was proven before it, so the proofs are true once the
// batch is durable.
func (c *copier) takeFlush() *flush {
	f := &flush{batch: c.batch, bytes: c.batchBytes, proofs: c.proofs}
	c.batch, c.batchBytes, c.proofs = nil, 0, nil
	return f
}

// expand links a read block to its children, queues those still to walk, and
// finishes the block when none remain.
func (c *copier) expand(ctx context.Context, n *node, refs []*block.BlockRef, kids map[block.RefKey]any) error {
	// Link the children, collecting the ones not seen in this run.
	var fresh []*node
	for _, ref := range refs {
		if ref.GetEmpty() {
			continue
		}
		key := ref.Key()
		child := c.nodes[key]
		if child == nil {
			child = &node{ref: ref, typ: kids[key], under: n}
			c.nodes[key] = child
			fresh = append(fresh, child)
		} else if child.typ == nil && !child.popped {
			child.typ = kids[key]
		}

		// Only a block with a hole under it stays in nodes once done.
		if child.done {
			n.holed = true
			continue
		}

		// A block listing a child twice waits for it once.
		if last := len(child.parents) - 1; last < 0 || child.parents[last] != n {
			child.parents = append(child.parents, n)
			n.waiting++
		}
	}

	// Queue the fresh children and drop the proven ones.
	proven, err := c.enqueue(ctx, fresh)
	if err != nil {
		return err
	}
	for _, child := range proven {
		child.parents = nil
		n.waiting--
	}

	// Finish a block with nothing left under it.
	if n.waiting == 0 {
		c.finish(n)
	}
	return nil
}

// enqueue queues the nodes that are not proven, noting which of them the
// target holds, and returns those that are proven, forgotten from the walk.
// Only a proof ends the walk at a block. A block may be packed before some of
// its children, so a block the target holds may have children it lacks.
func (c *copier) enqueue(ctx context.Context, nodes []*node) ([]*node, error) {
	// Ask the proofs and the target's index about all of them at once.
	if len(nodes) == 0 {
		return nil, nil
	}
	refs := make([]*block.BlockRef, len(nodes))
	for i, n := range nodes {
		refs[i] = n.ref
	}
	proven, err := c.proven(ctx, refs)
	if err != nil {
		return nil, err
	}
	held, err := c.opts.Target.LocateBlocks(ctx, refs)
	if err != nil {
		return nil, errors.Wrap(err, "locate blocks")
	}

	// Split the nodes.
	var skipped []*node
	for i, n := range nodes {
		if proven[i] {
			delete(c.nodes, n.ref.Key())
			skipped = append(skipped, n)
			continue
		}
		n.held = held[i]
		c.queue = append(c.queue, n)
	}
	return skipped, nil
}

// proven reports which refs have a proof, committed or on its way.
func (c *copier) proven(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Check the proofs on their way to the store.
	out := make([]bool, len(refs))
	c.provingMtx.Lock()
	for i, ref := range refs {
		_, out[i] = c.proving[ref.Key()]
	}
	c.provingMtx.Unlock()

	// Check the rest in one read.
	tx, err := c.opts.Proofs.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	for i, ref := range refs {
		if out[i] {
			continue
		}
		_, out[i], err = tx.Get(ctx, packfile.BlockKey(ref.GetHash()))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// finish completes a walked block, then each parent it released. A block with
// no hole under it is proven and leaves the walk. One with a hole stays, so a
// parent that reaches it later inherits the hole.
func (c *copier) finish(n *node) {
	stack := []*node{n}
	for len(stack) != 0 {
		// Complete the block.
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		// Queue a block still riding to be placed before its proof.
		n.done = true
		c.finishRide(n)
		if !n.holed {
			c.prove(n)
		}

		// Release each parent.
		for _, parent := range n.parents {
			parent.holed = parent.holed || n.holed
			parent.waiting--
			if parent.waiting == 0 {
				stack = append(stack, parent)
			}
		}
		n.parents = nil
	}
}

// prove records a block as proven in this run and forgets it.
func (c *copier) prove(n *node) {
	// Move the block from the walk to the proofs waiting for their blocks'
	// places. Every block under it was popped before now.
	key := n.ref.Key()
	delete(c.nodes, key)
	c.order.proofs = append(c.order.proofs, heldProof{ref: n.ref, need: c.order.next})
	c.releaseProofs()

	// Mark it pending until the proof commits.
	c.provingMtx.Lock()
	c.proving[key] = struct{}{}
	c.provingMtx.Unlock()
}

// runFlusher uploads up to c.uploads packs at once and commits their proofs in
// order, each only after its own pack and every earlier one are durable. A
// proof records blocks in earlier packs too, so a later pack finishing first
// must not commit its proofs. A failure stops the walk and drains the rest:
// their proofs stay uncommitted, and the only cost is a repeated walk.
func (c *copier) runFlusher(ctx context.Context, stop context.CancelCauseFunc) error {
	// Upload and commit sequentially when only one upload runs at once, so
	// the flusher never pulls a second pack off flushes while one uploads.
	if c.uploads == 1 {
		var failed error
		for f := range c.flushes {
			if failed != nil {
				continue
			}
			err := c.upload(ctx, f)
			if err == nil {
				err = c.commitProofs(ctx, f)
			}
			if failed = err; failed != nil {
				stop(failed)
			}
		}
		return failed
	}

	// Commit in order. The queue holds the uploads behind the one the
	// committer waits on, so the queue bounds how many uploads run.
	queue := make(chan *flush, c.uploads-1)
	committed := make(chan error, 1)
	go func() {
		var failed error
		for f := range queue {
			err := <-f.uploaded
			if failed != nil {
				continue
			}
			if err == nil {
				err = c.commitProofs(ctx, f)
			}
			if failed = err; failed != nil {
				stop(failed)
			}
		}
		committed <- failed
	}()

	// Start each upload once it has a place in the queue.
	for f := range c.flushes {
		f.uploaded = make(chan error, 1)
		queue <- f
		go func() { f.uploaded <- c.upload(ctx, f) }()
	}
	close(queue)
	return <-committed
}

// upload stores a flush's records, then its pack. The records go first: a pack
// with no proof yet is read back on resume and not written again.
func (c *copier) upload(ctx context.Context, f *flush) error {
	// Skip a flush that carries only proofs.
	if len(f.batch) == 0 {
		return nil
	}

	// Store the records of the blocks, such as their child lists.
	if c.opts.BeforeWrite != nil {
		if err := c.opts.BeforeWrite(ctx, f.batch); err != nil {
			return errors.Wrap(err, "record the pack's blocks")
		}
	}
	if c.opts.Graph != nil {
		if err := c.opts.Graph.Write(ctx, f.batch); err != nil {
			return errors.Wrap(err, "write graph records")
		}
	}

	// Write the pack.
	if _, err := c.opts.Target.PutBlockBatch(ctx, f.batch); err != nil {
		return errors.Wrap(err, "write pack")
	}
	return nil
}

// commitProofs commits the proofs of a durable flush and reports it.
func (c *copier) commitProofs(ctx context.Context, f *flush) error {
	// Commit the proofs in one transaction.
	if len(f.proofs) != 0 {
		tx, err := c.opts.Proofs.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		defer tx.Discard()
		for _, ref := range f.proofs {
			if err := tx.Set(ctx, packfile.BlockKey(ref.GetHash()), []byte{1}); err != nil {
				return err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return errors.Wrap(err, "commit proofs")
		}
	}

	// Forget the proofs the store now holds.
	c.provingMtx.Lock()
	for _, ref := range f.proofs {
		delete(c.proving, ref.Key())
	}
	c.provingMtx.Unlock()

	// Count the flush and report.
	c.count(func(r *Result) {
		r.Written += uint64(len(f.batch))
		r.WrittenBytes += uint64(f.bytes) //nolint:gosec // a byte count is never negative.
		r.Proven += uint64(len(f.proofs))
		if len(f.batch) != 0 {
			r.Packs++
		}
	})
	if c.opts.Progress != nil {
		c.opts.Progress(c.snapshot())
	}
	return nil
}

// count updates the result.
func (c *copier) count(update func(*Result)) {
	c.resultMtx.Lock()
	defer c.resultMtx.Unlock()
	update(&c.result)
}

// snapshot returns a copy of the counts.
func (c *copier) snapshot() Result {
	// Hold the counts, then copy them with their map.
	c.resultMtx.Lock()
	defer c.resultMtx.Unlock()
	result := c.result
	result.Holes = maps.Clone(c.result.Holes)
	return result
}
