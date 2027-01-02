package packcopy

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// fetchRead is the outcome of reading a batch of queued blocks.
type fetchRead struct {
	// rows are the blocks to read.
	rows []*fetchRow
	// answered marks the blocks a source served and the walk can go below.
	answered []bool
	// waits marks the blocks a source served whose decoding reads others.
	waits []bool
	// reasons says why each other block is not answered.
	reasons []string
	// reached are the children of the answered blocks.
	reached []TypedRef
	// held are the refs of the answered blocks the walk does not follow, and
	// after examine only those whose target the Holder holds.
	held []HeldRef
	// waited is set for blocks of the waiting lane, which are decoded together
	// once the batch is read.
	waited bool
	// batched are those blocks.
	batched []batchedRead
	// undecoded are the answered blocks read by their recorded refs alone.
	undecoded []*fetchRow
	// short counts the answered blocks whose recorded refs lacked a child.
	short uint64
	// checked are the answered blocks, kept only for a Check.
	checked []CheckedBlock
	// stop is the spent budget or the throttled source that ends the pass.
	stop error
}

// batchedRead is a block of the waiting lane a source served.
type batchedRead struct {
	// i is the block's index in the rows.
	i int
	// stored is the verified block.
	stored *block.StoredBlock
}

// newFetchRead returns the outcome of rows before any read.
func newFetchRead(rows []*fetchRow) *fetchRead {
	r := &fetchRead{rows: rows, answered: make([]bool, len(rows)), waits: make([]bool, len(rows)), reasons: make([]string, len(rows))}
	for i := range r.reasons {
		r.reasons[i] = ReasonMissing
	}
	return r
}

// read asks each source in order for the blocks no earlier one answered. It
// keeps the children of each block and none of its bytes. An error stops the
// pass, and what r holds by then is still true.
func (f *fetcher) read(ctx context.Context, sources []Source, r *fetchRead) error {
	for _, src := range sources {
		// Collect the blocks still without an answer.
		var idxs []int
		var refs []*block.BlockRef
		for i, row := range r.rows {
			if !r.answered[i] && !r.waits[i] {
				idxs = append(idxs, i)
				refs = append(refs, row.ref)
			}
		}
		if len(refs) == 0 {
			return nil
		}

		// Read them, taking one answer at a time.
		err := readSourceBatch(ctx, src, refs, func(j int, stored *block.StoredBlock, err error) error {
			return f.answer(ctx, src, r, idxs[j], stored, err)
		})
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			return err
		}
		if err := f.decodeBatched(ctx, r); err != nil {
			return err
		}
		if r.stop != nil {
			return r.stop
		}
	}
	return nil
}

// readSourceBatch reads refs from src in batches when it can. Calls of fn never
// overlap.
func readSourceBatch(ctx context.Context, src Source, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	if batcher, ok := src.(BatchSource); ok {
		if isLocalSource(src) {
			return readLocalBatch(ctx, batcher, refs, fn)
		}
		return batcher.GetStoredBlockBatch(ctx, refs, fn)
	}
	for i, ref := range refs {
		stored, err := src.GetStoredBlock(ctx, ref)
		if err := fn(i, stored, err); err != nil {
			return err
		}
	}
	return nil
}

// answer records what src said of the block at index i.
func (f *fetcher) answer(ctx context.Context, src Source, r *fetchRead, i int, stored *block.StoredBlock, err error) error {
	// Let the reads in flight finish when the source refuses more. It
	// refuses the rest of the batch without a request.
	if isBudgetOrSlowDown(err) {
		r.stop = err
		return nil
	}

	// Check the block, then decode it for its refs, now or in its lane's turn.
	row := r.rows[i]
	stored, reason, err := classifyRead(ctx, src, row.ref, stored, err)
	if err != nil {
		return err
	}
	if reason != "" {
		r.reasons[i] = worseReason(r.reasons[i], reason)
		return nil
	}
	if r.waited {
		r.batched = append(r.batched, batchedRead{i: i, stored: stored})
		return nil
	}
	if bt, ok := f.opts.Typer.(BatchTyper); ok && bt.Waits(row.typ, stored.Data) {
		r.waits[i] = true
		return nil
	}
	return f.decode(ctx, r, i, stored)
}

// decodeBatched decodes the blocks of the waiting lane a source served.
func (f *fetcher) decodeBatched(ctx context.Context, r *fetchRead) error {
	// Prepare the typer for all of them.
	bt, ok := f.opts.Typer.(BatchTyper)
	if !ok || len(r.batched) == 0 {
		return nil
	}
	blocks := make([]TypedData, len(r.batched))
	for j, b := range r.batched {
		blocks[j] = TypedData{Type: r.rows[b.i].typ, Data: b.stored.Data}
	}
	if err := bt.Prepare(ctx, blocks); err != nil {
		return err
	}

	// Decode each.
	for _, b := range r.batched {
		if err := f.decode(ctx, r, b.i, b.stored); err != nil {
			return err
		}
	}
	r.batched = nil
	return nil
}

// decode records the children of stored, the verified block at index i.
func (f *fetcher) decode(ctx context.Context, r *fetchRead, i int, stored *block.StoredBlock) error {
	// Decode the block by its type.
	var typer Typer
	if f.opts.Typer != nil {
		typer = f.opts.Typer
	}
	row := r.rows[i]
	dec, err := decodeTyped(ctx, typer, row.typ, row.ref, stored)
	if err != nil {
		return err
	}
	served := stored
	stored, kids, reason := applyDecoded(served, dec, row.typ != nil)
	if reason != "" {
		r.reasons[i] = worseReason(r.reasons[i], reason)
		return nil
	}

	// Note a block nothing decoded, and one whose recorded refs were short.
	r.answered[i] = true
	if dec == nil {
		row.leaf = len(stored.Refs) == 0
		r.undecoded = append(r.undecoded, row)
	} else if served.RefsSource.Recorded() && len(lackedRefs(served.Refs, stored.Refs)) != 0 {
		r.short++
	}

	// Keep the children and the held-only refs.
	if f.opts.Check != nil {
		r.checked = append(r.checked, CheckedBlock{Ref: row.ref, Stored: served, Decoded: dec})
	}
	for _, ref := range stored.HeldRefs {
		if !ref.GetEmpty() {
			r.held = append(r.held, HeldRef{Block: row.ref, Target: ref})
		}
	}
	for _, ref := range stored.Refs {
		if !ref.GetEmpty() {
			r.reached = append(r.reached, TypedRef{Ref: ref, Type: kids[ref.Key()]})
		}
	}
	return nil
}
