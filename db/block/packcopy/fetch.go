package packcopy

import (
	"context"
	"maps"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/packfile"
)

const (
	// fetchLocalBatch is the number of queued blocks one local batch looks up.
	fetchLocalBatch = 4096
	// fetchRemoteBatch is the number of queued blocks one remote batch reads,
	// in the order of their places. At 8 blocks a request it is about 2,000
	// requests, so a paced copy commits every few minutes.
	fetchRemoteBatch = 16384
	// fetchTries is the number of batches that try a block whose read fails.
	fetchTries = 3
	// fetchOutage is the fewest blocks whose reads must all fail for a batch
	// to mean that the source is down, rather than that these blocks are bad.
	fetchOutage = 64
)

// FetchResult reports a fetch pass.
type FetchResult struct {
	// Local is the blocks a local source held, not counting a second read of
	// a block that waited to be decoded.
	Local uint64
	// Fetched is the blocks read from the other sources.
	Fetched uint64
	// Queued is the blocks this run added to its queue less those it finished.
	// It is negative once a resumed run has finished more than it added.
	Queued int64
	// Restarted is set when the saved queue held a type this build cannot
	// load, so the pass began again from the roots.
	Restarted bool
	// Dropped counts the blocks no source served, by hole reason. The copy
	// meets them again and lists them.
	Dropped map[string]uint64
	// Stranded counts the blocks the placed store holds that a block the pass
	// read names, by a held-only ref or by a hash its type does not report, and
	// that no followed ref reached. A copy leaves them behind. The count covers
	// every run over the queue, is set once the pass ends, and must be zero, or
	// explained, before the source is deleted. It can fall until the queue is
	// empty.
	Stranded uint64
	// Short counts the blocks whose source recorded fewer refs than their
	// bytes name. The pass follows what the bytes name.
	Short uint64
	// Untyped counts the blocks no type reached. The pass went below them by
	// their recorded refs alone, which may lack a child. It covers every run
	// over the queue and is set once the pass ends.
	Untyped uint64
	// Undecodable counts, in the same way, the blocks their type does not
	// decode.
	Undecodable uint64
}

// Fetch reads what opts.Roots reach into opts.Cache in the order of the
// blocks' places, so nearby blocks share a request. It writes no pack and no
// proof: a copy that follows finds its blocks in the cache, and reads from the
// source itself any block the pass dropped.
//
// Each batch reads the packs with the most queued blocks, until the queue is
// empty. A batch leaves the queue in one transaction, after the cache holds it, so a
// crash repeats at most one batch. An error, such as a spent budget, stops the
// pass after the blocks already read are committed.
func Fetch(ctx context.Context, opts *FetchOptions) (*FetchResult, error) {
	// Open the queue with its types.
	local, remote := splitLocalSources(opts.Sources)
	f := &fetcher{
		opts:   opts,
		local:  local,
		remote: remote,
		result: FetchResult{Dropped: make(map[string]uint64)},
	}
	restarted, err := f.queue.open(ctx, opts.Queue, opts.Typer)
	if err != nil {
		return nil, errors.Wrap(err, "open the fetch queue")
	}
	f.result.Restarted = restarted

	// Queue the roots, then read until nothing is left.
	err = f.seed(ctx)
	for err == nil {
		var more bool
		if more, err = f.step(ctx); !more {
			break
		}
	}

	// Report the undecoded blocks, whatever ended the pass.
	uerr := f.queue.eachUndecoded(context.WithoutCancel(ctx), func(b UndecodedBlock) error {
		if b.Typed {
			f.result.Undecodable++
		} else {
			f.result.Untyped++
		}
		if f.opts.Undecoded != nil {
			f.opts.Undecoded(b)
		}
		return nil
	})
	if err == nil {
		err = uerr
	}

	// Report what the refs not followed leave behind.
	serr := f.reportStranded(context.WithoutCancel(ctx))
	if err == nil {
		err = serr
	}
	result := f.snapshot()
	return &result, err
}

// reportStranded counts and reports the targets no followed ref reached.
func (f *fetcher) reportStranded(ctx context.Context) error {
	return f.queue.eachStranded(ctx, func(h HeldRef) error {
		// Skip a target the copy holds with everything below it.
		if f.opts.Proofs != nil {
			left, err := f.unproven(ctx, []TypedRef{{Ref: h.Target}})
			if err != nil || len(left) == 0 {
				return err
			}
		}
		f.result.Stranded++
		if f.opts.Stranded != nil {
			f.opts.Stranded(h)
		}
		return nil
	})
}

// fetcher holds the state of one Fetch call.
type fetcher struct {
	// opts configures the pass.
	opts *FetchOptions
	// local and remote are the sources, split where the local ones end.
	local, remote []Source
	// queue holds the blocks reached and not read.
	queue fetchQueue
	// result is the counts so far.
	result FetchResult
}

// snapshot returns a copy of the counts.
func (f *fetcher) snapshot() FetchResult {
	result := f.result
	result.Dropped = maps.Clone(f.result.Dropped)
	return result
}

// seed queues the roots.
func (f *fetcher) seed(ctx context.Context) error {
	roots := make([]TypedRef, 0, len(f.opts.Roots))
	for _, ref := range f.opts.Roots {
		root := TypedRef{Ref: ref}
		if f.opts.Typer != nil {
			root.Type = f.opts.Typer.RootType(ref)
		}
		roots = append(roots, root)
	}
	return f.commit(ctx, &fetchChange{reached: roots})
}

// step handles one batch: queued blocks not yet looked up locally, or when
// there are none, blocks to read from the other sources, or when there are none
// of those either, blocks that waited to be decoded. It returns false when the
// queue is empty.
func (f *fetcher) step(ctx context.Context) (bool, error) {
	// Look up blocks locally first, so that every block to fetch is placed in
	// the queue before a batch picks its packs.
	limit := f.opts.localBatch
	if limit == 0 {
		limit = fetchLocalBatch
	}
	rows, err := f.queue.take(ctx, laneLocal, limit)
	if err != nil {
		return false, err
	}
	if len(rows) != 0 {
		return true, f.stepLocal(ctx, rows)
	}

	// Read the next blocks, of the packs with the most queued.
	limit = f.opts.remoteBatch
	if limit == 0 {
		limit = fetchRemoteBatch
	}
	if rows, err = f.queue.takeRemote(ctx, limit); err != nil {
		return false, err
	}
	if len(rows) != 0 {
		return true, f.stepRemote(ctx, rows)
	}

	// Decode the blocks that need others, which are now local.
	limit = f.opts.localBatch
	if limit == 0 {
		limit = fetchLocalBatch
	}
	if rows, err = f.queue.take(ctx, laneWaiting, limit); err != nil || len(rows) == 0 {
		return false, err
	}
	return true, f.stepWaiting(ctx, rows)
}

// stepWaiting decodes rows of the waiting lane together. Every read before has
// settled, so the blocks their decoding reads are in the cache, unless no
// source holds them.
func (f *fetcher) stepWaiting(ctx context.Context, rows []*fetchRow) error {
	// Read the blocks back.
	read := newFetchRead(rows)
	read.waited = true
	if err := f.read(ctx, f.opts.Sources, read); err != nil {
		return err
	}
	if err := f.examine(ctx, read); err != nil {
		return err
	}

	// Finish them all. They were counted when they were first read.
	for i := range rows {
		if !read.answered[i] {
			f.drop(rows[i], read.reasons[i])
		}
	}
	return f.commit(ctx, &fetchChange{finished: rows, undecoded: read.undecoded, held: read.held, reached: read.reached})
}

// stepLocal reads rows from the local sources and places the misses.
func (f *fetcher) stepLocal(ctx context.Context, rows []*fetchRow) error {
	// Read the blocks. A stop loses only lookups.
	read := newFetchRead(rows)
	if err := f.read(ctx, f.local, read); err != nil {
		return err
	}

	// Finish the blocks found, and place the others.
	if err := f.examine(ctx, read); err != nil {
		return err
	}
	change := &fetchChange{undecoded: read.undecoded, held: read.held, reached: read.reached}
	var refs []*block.BlockRef
	for i, row := range rows {
		if read.answered[i] {
			change.finished = append(change.finished, row)
			continue
		}
		if read.waits[i] {
			change.waiting = append(change.waiting, row)
			continue
		}
		change.missed = append(change.missed, row)
		refs = append(refs, row.ref)
	}
	if len(refs) != 0 {
		var err error
		if change.places, err = f.place(ctx, refs); err != nil {
			return errors.Wrap(err, "place blocks")
		}
	}

	// Commit the batch.
	f.result.Local += uint64(len(change.finished) + len(change.waiting))
	return f.commit(ctx, change)
}

// drop counts and reports a block no source served.
func (f *fetcher) drop(row *fetchRow, reason string) {
	f.result.Dropped[reason]++
	if f.opts.Dropped != nil {
		f.opts.Dropped(row.ref, reason)
	}
}

// examine checks the blocks of a batch and looks up its held-only refs.
func (f *fetcher) examine(ctx context.Context, read *fetchRead) error {
	// Count the short records and pass the batch to the caller's check.
	f.result.Short += read.short
	if f.opts.Check != nil && len(read.checked) != 0 {
		if err := f.opts.Check(ctx, read.checked); err != nil {
			return errors.Wrap(err, "check blocks")
		}
	}

	// Keep the held-only refs to blocks of the store being copied.
	var err error
	read.held, err = f.locateHeld(ctx, read.held)
	return err
}

// locateHeld returns the refs of held whose target the Holder holds.
func (f *fetcher) locateHeld(ctx context.Context, held []HeldRef) ([]HeldRef, error) {
	// Look the targets up, several runs of them at once.
	if len(held) == 0 || f.opts.Holder == nil {
		return nil, nil
	}
	found := make([]bool, len(held))
	err := eachRun(ctx, len(held), func(ctx context.Context, start, end int) error {
		// Look one run up.
		refs := make([]*block.BlockRef, end-start)
		for i, h := range held[start:end] {
			refs[i] = h.Target
		}
		run, err := f.opts.Holder.LocateBlocks(ctx, refs)
		copy(found[start:end], run)
		return err
	})
	if err != nil {
		return nil, errors.Wrap(err, "locate held refs")
	}

	// Keep those it holds.
	var out []HeldRef
	for i, h := range held {
		if found[i] {
			out = append(out, h)
		}
	}
	return out, nil
}

// place returns the places of refs, looking up several runs of them at once.
func (f *fetcher) place(ctx context.Context, refs []*block.BlockRef) ([]block_store_s3.BlockPlace, error) {
	places := make([]block_store_s3.BlockPlace, len(refs))
	if f.opts.Placer == nil {
		return places, nil
	}
	err := eachRun(ctx, len(refs), func(ctx context.Context, start, end int) error {
		run, err := f.opts.Placer.PlaceBlocks(ctx, refs[start:end])
		copy(places[start:end], run)
		return err
	})
	return places, err
}

// stepRemote reads rows from the other sources into the cache.
func (f *fetcher) stepRemote(ctx context.Context, rows []*fetchRow) error {
	// Look the places up again, several runs at once. The source looks them
	// up one at a time before it reads, and in an index larger than memory
	// each lookup waits for the disk unless this one just read its pages.
	refs := make([]*block.BlockRef, len(rows))
	for i, row := range rows {
		refs[i] = row.ref
	}
	if _, err := f.place(ctx, refs); err != nil {
		return errors.Wrap(err, "place blocks")
	}

	// Read the blocks, keeping the error that stopped the reads.
	read := newFetchRead(rows)
	readErr := f.read(ctx, f.remote, read)
	if err := f.examine(context.WithoutCancel(ctx), read); err != nil {
		return err
	}

	// Sort the rows. A stopped batch leaves its unread rows queued. A failed
	// read stays queued for a later batch.
	change := &fetchChange{undecoded: read.undecoded, held: read.held, reached: read.reached}
	type drop struct {
		row    *fetchRow
		reason string
	}
	var dropped []drop
	var failed int
	for i, row := range rows {
		// Move a row whose decoding reads others to its lane.
		if read.waits[i] {
			change.waiting = append(change.waiting, row)
			continue
		}

		// Keep a row the batch did not finish.
		if !read.answered[i] {
			if readErr != nil {
				continue
			}
			if read.reasons[i] == ReasonError {
				failed++
				if row.tries++; row.tries < fetchTries {
					change.retried = append(change.retried, row)
					continue
				}
			}
			dropped = append(dropped, drop{row: row, reason: read.reasons[i]})
		}
		change.finished = append(change.finished, row)
	}

	// Stop when the source is down, before the batches use up every
	// block's tries.
	if failed >= fetchOutage && failed == len(rows) {
		return errors.Errorf("all %d reads of a batch failed", failed)
	}

	// Commit what was read, even when the pass is stopping.
	f.result.Fetched += uint64(len(change.waiting) + len(change.finished) - len(dropped)) //nolint:gosec // every dropped row is finished.
	for _, d := range dropped {
		f.drop(d.row, d.reason)
	}
	if err := f.commit(context.WithoutCancel(ctx), change); err != nil {
		return err
	}
	return readErr
}

// commit moves a batch out of the queue and queues the blocks it reached.
func (f *fetcher) commit(ctx context.Context, change *fetchChange) error {
	// Make the fetched blocks durable before their rows go.
	if f.opts.Cache != nil {
		if err := f.opts.Cache.Flush(); err != nil {
			return errors.Wrap(err, "flush the fetched blocks")
		}
	}

	// Leave out the proven blocks, whose copies are durable with everything
	// below them.
	var err error
	if f.opts.Proofs != nil {
		if change.reached, err = f.unproven(ctx, change.reached); err != nil {
			return errors.Wrap(err, "look up proofs")
		}
	}

	// Change the queue in one transaction.
	added, err := f.queue.apply(ctx, change)
	if err != nil {
		return errors.Wrap(err, "write the fetch queue")
	}
	f.result.Queued += int64(added) - int64(len(change.finished))
	if f.opts.Progress != nil {
		f.opts.Progress(f.snapshot())
	}
	return nil
}

// unproven returns the refs with no proof, dropping empty ones.
func (f *fetcher) unproven(ctx context.Context, refs []TypedRef) ([]TypedRef, error) {
	// Open one read for all of them.
	if len(refs) == 0 {
		return nil, nil
	}
	tx, err := f.opts.Proofs.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Keep the refs with no proof.
	out := refs[:0]
	for _, t := range refs {
		if t.Ref.GetEmpty() {
			continue
		}
		proven, err := tx.Exists(ctx, packfile.BlockKey(t.Ref.GetHash()))
		if err != nil {
			return nil, err
		}
		if !proven {
			out = append(out, t)
		}
	}
	return out, nil
}
