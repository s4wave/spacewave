package packcopy

import (
	"bytes"
	"context"
	"slices"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// Reasons a verified copy fails for a block it holds.
const (
	// FaultPackRefs is a block whose pack records other refs than its bytes
	// name.
	FaultPackRefs = "pack-refs"
	// FaultNoList is a block without a child list, which a collector takes as
	// not stored.
	FaultNoList = "no-list"
	// FaultUntyped is a block no typed parent reached. Only recorded refs vouch
	// for what lies below it, and both the pack and the child list may lack the
	// same child.
	FaultUntyped = "untyped"
	// FaultUndecoded is a block its type does not decode, with the same doubt.
	FaultUndecoded = "undecoded"
	// FaultLeafSuffix ends either when the pack records no refs, as an old pack
	// did for a block whose refs it did not know.
	FaultLeafSuffix = "-leaf"
	// FaultList is a block whose child list differs from its refs, which would
	// let a collector free a live child.
	FaultList = "list"
	// FaultStranded is a block with a held-only ref to a block of the source
	// store that nothing else reaches, so the copy lacks it.
	FaultStranded = "stranded"
)

// VerifyOptions configures Verify.
type VerifyOptions struct {
	// Roots are the blocks the copy was made from.
	Roots []*block.BlockRef
	// Target serves the copy's blocks, and nothing the copy does not hold.
	Target Source
	// Holder reports the blocks of the store the copy was made from, so that a
	// held-only ref to one the copy left behind is a fault. Nil skips that
	// check.
	Holder Locator
	// Placer places the target's blocks, so they are read in the order of the
	// packs, nil for none.
	Placer Placer
	// Lists is the account store that holds the copy's child lists.
	Lists kvtx.Store
	// Queue holds the pass's position. It must not be the copy's own.
	Queue kvtx.Store
	// Typer types the blocks, nil for none.
	Typer SavingTyper
	// Fault is called with each fault, and with the hole reason of each block
	// the target does not serve, nil for none. Calls may overlap.
	Fault func(ref *block.BlockRef, fault string)
	// Progress is called after each batch, nil for none.
	Progress func(VerifyResult)
}

// VerifyResult reports a verify pass.
type VerifyResult struct {
	// Blocks is the blocks read and matched to their hash.
	Blocks uint64
	// Undecoded is those among them whose refs only their pack vouches for,
	// since they have no type or their type does not decode them. It is set
	// once the pass ends.
	Undecoded uint64
	// Faults is the other faults found in them.
	Faults uint64
	// Absent counts the blocks the target did not serve, by hole reason.
	Absent map[string]uint64
	// Queued is the blocks reached and not read yet.
	Queued int64
}

// Good reports whether a finished pass found the copy whole.
func (r *VerifyResult) Good() bool {
	return r.Faults == 0 && r.Undecoded == 0 && len(r.Absent) == 0
}

// Verify reads everything opts.Roots reach from the copy alone. It checks each
// block's bytes against its hash, and compares the refs its bytes name with
// those its pack records and with its child list. It takes nothing on the
// copy's word: it reads no proof and no record of the copy's progress. A block
// whose bytes it cannot decode is a fault too. The queue must be empty, since a
// resumed pass would report only the blocks it read itself.
func Verify(ctx context.Context, opts *VerifyOptions) (*VerifyResult, error) {
	// Sweep the target, checking each batch.
	v := &verifier{opts: opts}
	fetch := &FetchOptions{
		Roots:   opts.Roots,
		Sources: []Source{opts.Target},
		Placer:  opts.Placer,
		Queue:   opts.Queue,
		Typer:   opts.Typer,
		Check:   v.check,
		Dropped: v.report,
		Holder:  opts.Holder,
		Stranded: func(h HeldRef) {
			v.fault(h.Block, FaultStranded)
		},
		Undecoded: func(b UndecodedBlock) {
			fault := FaultUntyped
			if b.Typed {
				fault = FaultUndecoded
			}
			if b.Leaf {
				fault += FaultLeafSuffix
			}
			v.report(b.Ref, fault)
		},
	}
	if opts.Progress != nil {
		fetch.Progress = func(p FetchResult) { opts.Progress(v.result(&p)) }
	}
	swept, err := Fetch(ctx, fetch)
	if swept == nil {
		return nil, err
	}
	result := v.result(swept)
	return &result, err
}

// verifier holds the counts of one Verify call.
type verifier struct {
	// opts configures the pass.
	opts *VerifyOptions
	// faults is the count so far.
	faults atomic.Uint64
}

// result joins the sweep's counts with the verifier's.
func (v *verifier) result(p *FetchResult) VerifyResult {
	return VerifyResult{
		Blocks:    p.Local + p.Fetched,
		Undecoded: p.Untyped + p.Undecodable,
		Faults:    v.faults.Load(),
		Absent:    p.Dropped,
		Queued:    p.Queued,
	}
}

// check compares the refs of a batch of blocks, several runs of them at once.
func (v *verifier) check(ctx context.Context, blocks []CheckedBlock) error {
	return eachRun(ctx, len(blocks), func(ctx context.Context, start, end int) error {
		// Read the child lists from one snapshot.
		tx, err := v.opts.Lists.NewTransaction(ctx, false)
		if err != nil {
			return err
		}
		defer tx.Discard()
		rec := volume_kvtx.OpenRecords(tx)
		for i := range blocks[start:end] {
			if err := v.checkBlock(ctx, rec, &blocks[start+i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// checkBlock compares the refs of one block.
func (v *verifier) checkBlock(ctx context.Context, rec *block_gc.Records, b *CheckedBlock) error {
	// Take the refs the pack records and the ones the block's bytes name. A
	// ref only the pack records keeps a block that may be dead, which is safe.
	// One it lacks is lost to whoever trusts the pack.
	refs := b.Stored.Refs
	if b.Decoded != nil {
		lacks := lackedRefs(refs, b.Decoded.IdentityEdges().Walk)
		if b.Stored.RefsSource.Recorded() && len(lacks) != 0 {
			v.fault(b.Ref, FaultPackRefs)
		}
		refs = slices.Concat(refs, lacks)
	}

	// Compare them with the child list.
	list, found, err := rec.GetEdges(ctx, b.Ref)
	if err != nil {
		return errors.Wrap(err, "read a child list")
	}
	if !found {
		v.fault(b.Ref, FaultNoList)
	} else if !sameRefs(refs, list.Walk) {
		v.fault(b.Ref, FaultList)
	}
	return nil
}

// fault counts and reports one fault.
func (v *verifier) fault(ref *block.BlockRef, fault string) {
	v.faults.Add(1)
	v.report(ref, fault)
}

// report passes one fault or absent block on.
func (v *verifier) report(ref *block.BlockRef, fault string) {
	if v.opts.Fault != nil {
		v.opts.Fault(ref, fault)
	}
}

// sameRefs reports whether a and b name the same blocks, whatever their order
// and repeats.
func sameRefs(a, b []*block.BlockRef) bool {
	return bytes.Equal(block_gc.EncodeChildren(a), block_gc.EncodeChildren(b))
}
