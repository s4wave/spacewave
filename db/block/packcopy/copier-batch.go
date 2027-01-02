package packcopy

import (
	"context"
	"reflect"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/sirupsen/logrus"
)

// pendingNode pairs a queued node with the strongest failure reason seen by
// earlier sources that could not serve it.
type pendingNode struct {
	// node is the block waiting for a source to serve it.
	node *node
	// reason is the worst hole reason reported by earlier sources.
	reason string
}

// hasBatchSource reports whether any source in sources implements BatchSource.
func hasBatchSource(sources []Source) bool {
	for _, src := range sources {
		if _, ok := src.(BatchSource); ok {
			return true
		}
	}
	return false
}

// splitLocalSources separates the leading local sources (e.g. measure cache and
// local Volume snapshots) from the remaining sources without changing source
// priority order.
func splitLocalSources(sources []Source) (local, remote []Source) {
	split := 0
	for split < len(sources) && isLocalSource(sources[split]) {
		split++
	}
	return sources[:split], sources[split:]
}

// walkBatched runs the copy walk by expanding local-source hits in batches and
// accumulating remote misses up to remoteBatchMax so remote BatchSources (such
// as PackStore) merge nearby pack extents into single range GETs while
// streaming verified blocks straight to handle.
func (c *copier) walkBatched(ctx context.Context) error {
	// Split leading local sources from remote sources while preserving priority.
	localSources, remoteSources := splitLocalSources(c.opts.Sources)
	remotePending := make([]pendingNode, 0, min(remoteBatchMax, 256))
	localLimit := localBatchMax
	if c.opts.ReadAheadBytes > 0 {
		localLimit = min(localBatchMax, c.reads)
	}

	// Alternate greedy local expansion with batched remote fetches until drained.
	for {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if len(c.queue) == 0 && len(remotePending) == 0 {
			return nil
		}

		// Expand local hits from the DFS stack until remotePending fills,
		// the stack empties, or the local hits waiting to be placed behind
		// the remote misses reach the placement limit.
		for len(c.queue) > 0 && len(remotePending) < remoteBatchMax && (len(remotePending) == 0 || !c.placeFull()) {
			if err := context.Cause(ctx); err != nil {
				return err
			}
			if len(localSources) == 0 {
				take := min(len(c.queue), remoteBatchMax-len(remotePending))
				for _, n := range c.popBatch(take) {
					remotePending = append(remotePending, pendingNode{node: n, reason: ReasonMissing})
				}
				break
			}

			// Forget a spill that no remote miss was waiting on.
			if len(remotePending) == 0 {
				c.order.spilled = false
			}
			take := min(len(c.queue), localLimit)
			misses, err := c.tryLocalBatch(ctx, localSources, c.popBatch(take))
			if err != nil {
				return err
			}
			remotePending = append(remotePending, misses...)
		}
		if len(remotePending) == 0 {
			continue
		}

		// Fetch all accumulated remote misses in one batched cascade.
		if err := c.flushRemoteBatch(ctx, remoteSources, remotePending); err != nil {
			return err
		}
		remotePending = remotePending[:0]
		c.order.spilled = false
	}
}

// popBatch pops take nodes from the top of the LIFO DFS queue in DFS order,
// giving each its pop sequence.
func (c *copier) popBatch(take int) []*node {
	batch := make([]*node, take)
	for i := range take {
		last := len(c.queue) - 1
		batch[i] = c.queue[last]
		batch[i].popped = true
		c.queue[last] = nil
		c.queue = c.queue[:last]
		c.pop(batch[i])
	}
	return batch
}

// tryLocalBatch queries leading local sources in batch for nodes, handles hits
// immediately after each source's read transaction closes, and returns the
// remaining misses for the remote batch.
func (c *copier) tryLocalBatch(ctx context.Context, localSources []Source, nodes []*node) ([]pendingNode, error) {
	// Track unresolved nodes and their worst reason across local sources.
	unresolved := make([]pendingNode, len(nodes))
	for i, n := range nodes {
		unresolved[i] = pendingNode{node: n, reason: ReasonMissing}
	}

	// Cascade through each local source in priority order.
	for _, src := range localSources {
		if len(unresolved) == 0 {
			break
		}
		hits, misses, err := c.readLocalSourceBatch(ctx, src, unresolved)
		if err != nil {
			return nil, err
		}
		for i, res := range hits {
			hits[i] = readResult{}
			if herr := c.handle(ctx, res); herr != nil {
				return nil, herr
			}
		}
		unresolved = misses
	}
	return unresolved, nil
}

// readLocalSourceBatch reads one local source for pending nodes and separates
// typed hits from remaining misses without calling handle while the source's
// read transaction is open.
func (c *copier) readLocalSourceBatch(ctx context.Context, src Source, pending []pendingNode) ([]readResult, []pendingNode, error) {
	// Fetch raw blocks in one batch when supported, else one by one.
	refs := make([]*block.BlockRef, len(pending))
	for i, p := range pending {
		refs[i] = p.node.ref
	}
	type rawResp struct {
		stored *block.StoredBlock
		err    error
	}
	resps := make([]rawResp, len(pending))
	if batcher, ok := src.(BatchSource); ok {
		err := readLocalBatch(ctx, batcher, refs, func(i int, stored *block.StoredBlock, err error) error {
			resps[i] = rawResp{stored: stored, err: err}
			return nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, context.Cause(ctx)
			}
			if isBudgetOrSlowDown(err) {
				return nil, nil, err
			}

			// Leave the blocks to the next source, as failed reads.
			for i := range pending {
				pending[i].reason = worseReason(pending[i].reason, ReasonError)
			}
			return nil, pending, nil
		}
	} else {
		for i, ref := range refs {
			stored, err := src.GetStoredBlock(ctx, ref)
			resps[i] = rawResp{stored: stored, err: err}
		}
	}

	// Prepare the typer for the blocks whose decoding reads others.
	if bt, ok := c.opts.Typer.(BatchTyper); ok {
		var blocks []TypedData
		for i, p := range pending {
			if resps[i].stored != nil && bt.Waits(p.node.typ, resps[i].stored.Data) {
				blocks = append(blocks, TypedData{Type: p.node.typ, Data: resps[i].stored.Data})
			}
		}
		if err := bt.Prepare(ctx, blocks); err != nil {
			return nil, nil, err
		}
	}

	// Verify and type each response, partitioning hits from misses.
	hits := make([]readResult, 0, len(pending))
	misses := make([]pendingNode, 0, len(pending))
	for i, p := range pending {
		stored, reason, err := classifyRead(ctx, src, p.node.ref, resps[i].stored, resps[i].err)
		if err != nil {
			return nil, nil, err
		}
		if reason == "" {
			typed, kids, treason, terr := typeBlock(ctx, c.opts.Typer, p.node.typ, p.node.ref, stored)
			if terr != nil {
				return nil, nil, terr
			}
			if treason == "" {
				hits = append(hits, readResult{node: p.node, stored: typed, held: p.node.held, kids: kids})
				continue
			}
			reason = treason
		}
		p.reason = worseReason(p.reason, reason)
		misses = append(misses, p)
	}
	return hits, misses, nil
}

// flushRemoteBatch cascades pending nodes through remote sources (and
// optionally the target for held blocks), streaming hits directly to handle so
// remote batch memory stays bounded by the store's own range budget.
func (c *copier) flushRemoteBatch(ctx context.Context, remoteSources []Source, pending []pendingNode) error {
	// Track which pending slots have been handled and each slot's worst reason.
	answered := make([]bool, len(pending))
	reasons := make([]string, len(pending))
	for i, p := range pending {
		reasons[i] = p.reason
	}

	// Cascade unresolved slots through each remote source.
	for _, src := range remoteSources {
		if err := c.streamFromSource(ctx, src, pending, answered, reasons, false); err != nil {
			return err
		}
	}

	// Optionally read still-unresolved held blocks back from the target.
	if c.opts.ReadTarget {
		if err := c.streamFromSource(ctx, c.opts.Target, pending, answered, reasons, true); err != nil {
			return err
		}
	}

	// Record holes for every node no source could serve.
	for i, p := range pending {
		if answered[i] {
			continue
		}
		if err := c.handle(ctx, readResult{node: p.node, reason: reasons[i]}); err != nil {
			return err
		}
	}
	return nil
}

// streamFromSource reads all unresolved pending slots from src, calling handle
// as each verified and typed block arrives. When heldOnly is set, only slots
// with node.held are queried.
func (c *copier) streamFromSource(
	ctx context.Context,
	src Source,
	pending []pendingNode,
	answered []bool,
	reasons []string,
	heldOnly bool,
) error {
	// Collect the unresolved slot indices and refs for this source.
	var idxs []int
	var refs []*block.BlockRef
	for i, p := range pending {
		if answered[i] || (heldOnly && !p.node.held) {
			continue
		}
		idxs = append(idxs, i)
		refs = append(refs, p.node.ref)
	}
	if len(idxs) == 0 {
		return nil
	}

	// Stream batch results when the source implements BatchSource.
	if batcher, ok := src.(BatchSource); ok {
		// Decode after the batch the blocks whose decoding reads others: the
		// batch holds the source's read slots until it ends.
		bt, _ := c.opts.Typer.(BatchTyper)
		var later []int
		var blocks []TypedData
		var verified []*block.StoredBlock

		// Classify and verify each result, then decode it.
		var cbMtx sync.Mutex
		err := batcher.GetStoredBlockBatch(ctx, refs, func(j int, stored *block.StoredBlock, err error) error {
			// Serialize handle calls across concurrent batch run completions.
			cbMtx.Lock()
			defer cbMtx.Unlock()

			// Verify the block.
			idx := idxs[j]
			n := pending[idx].node
			stored, reason, cerr := classifyRead(ctx, src, n.ref, stored, err)
			if cerr != nil {
				return cerr
			}
			if reason != "" {
				reasons[idx] = worseReason(reasons[idx], reason)
				return nil
			}

			// Leave a block whose decoding reads others until the batch ends.
			if bt != nil && bt.Waits(n.typ, stored.Data) {
				later = append(later, idx)
				verified = append(verified, stored)
				blocks = append(blocks, TypedData{Type: n.typ, Data: stored.Data})
				return nil
			}
			return c.handleStored(ctx, pending, answered, reasons, idx, stored, heldOnly)
		})
		if err == nil && len(later) != 0 {
			err = bt.Prepare(ctx, blocks)
		}
		for i := 0; err == nil && i < len(later); i++ {
			err = c.handleStored(ctx, pending, answered, reasons, later[i], verified[i], heldOnly)
		}
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return err
		}
		return nil
	}

	// Fan out bounded concurrent single-block reads for non-batch sources.
	type singleRes struct {
		idx    int
		stored *block.StoredBlock
		kids   map[block.RefKey]any
		reason string
		err    error
	}
	sem := make(chan struct{}, c.reads)
	results := make(chan singleRes, len(idxs))
	var wg sync.WaitGroup
	for _, idx := range idxs {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			stored, kids, reason, err := c.readTyped(ctx, src, pending[idx].node)
			results <- singleRes{idx: idx, stored: stored, kids: kids, reason: reason, err: err}
		})
	}

	// Wait for all single-block readers and feed completed hits to handle.
	wg.Wait()
	close(results)
	for res := range results {
		if res.err != nil {
			return res.err
		}
		if res.reason != "" {
			reasons[res.idx] = worseReason(reasons[res.idx], res.reason)
			continue
		}
		answered[res.idx] = true
		n := pending[res.idx].node
		if err := c.handle(ctx, readResult{node: n, stored: res.stored, held: n.held || heldOnly, kids: res.kids}); err != nil {
			return err
		}
	}
	return nil
}

// handleStored decodes stored, the verified block of the pending slot idx, by
// its type and passes it to handle, or records why it cannot.
func (c *copier) handleStored(ctx context.Context, pending []pendingNode, answered []bool, reasons []string, idx int, stored *block.StoredBlock, heldOnly bool) error {
	// Decode the block.
	n := pending[idx].node
	typed, kids, reason, err := typeBlock(ctx, c.opts.Typer, n.typ, n.ref, stored)
	if err != nil {
		return err
	}
	if reason != "" {
		reasons[idx] = worseReason(reasons[idx], reason)
		return nil
	}

	// Answer its slot.
	answered[idx] = true
	return c.handle(ctx, readResult{node: n, stored: typed, held: n.held || heldOnly, kids: kids})
}

// classifyRead applies readFrom's error classification and hash verification to
// an already-completed read result.
func classifyRead(ctx context.Context, src Source, ref *block.BlockRef, stored *block.StoredBlock, err error) (*block.StoredBlock, string, error) {
	// Separate fatal errors, not-found, corruption and generic read errors.
	if ctx.Err() != nil {
		return nil, "", context.Cause(ctx)
	}
	if isBudgetOrSlowDown(err) {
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
			logrus.WithError(err).WithField("source", sourceTypeName(src)).WithField("ref", ref.MarshalString()).Warn("block read failed")
		}
		return nil, ReasonError, nil
	}
	if stored == nil {
		return nil, ReasonMissing, nil
	}

	// Verify block bytes against ref.
	if err := ref.VerifyData(stored.Data, false); err != nil {
		return nil, ReasonCorrupt, nil
	}
	return stored, "", nil
}

// sourceTypeName returns src's concrete type name without formatting its value.
func sourceTypeName(src Source) string {
	if t := reflect.TypeOf(src); t != nil {
		return t.String()
	}
	return "<nil>"
}
