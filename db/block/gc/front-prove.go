package block_gc

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// ProveFunc proves the child list of one block from its stored bytes data,
// given the refs its stored list names, listed, and whether it has a list,
// hasList. It returns the hashes the bytes name outside listed and true, or
// false when the bytes cannot show the list is complete, as refscan.Prove
// describes. The proven list is listed plus every named hash, as
// ListRebuild.VerifyNamedAs describes.
type ProveFunc func(ctx context.Context, ref *block.BlockRef, data []byte, listed []*block.BlockRef, hasList bool) (named []*block.BlockRef, ok bool, err error)

// StoredBlockReader reads a block the Volume stores, with its list.
type StoredBlockReader interface {
	// GetStoredBlock returns the block's bytes and refs, or nil when the
	// Volume does not store it.
	GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error)
}

// FrontProof is what one ProveFront call read and proved.
type FrontProof struct {
	// Read counts the front blocks whose stored bytes the call read.
	Read uint64
	// Absent counts the front blocks the Volume does not store, which a
	// walk from the roots verifies through the read chain instead.
	Absent uint64
	// Proved counts the blocks whose lists prove handed to the rebuild.
	Proved uint64
	// Unproved counts the blocks prove could not prove, which stay on the
	// front.
	Unproved uint64
	// Rebuild is the rebuild's tally of the proved blocks.
	Rebuild ListRebuildResult
	// Next is the front key the next call resumes at, nil once the call
	// reached the front's end.
	Next []byte
}

// ProveFront proves, with prove, the lists of up to limit blocks on the front
// from the front key from on, reading each from blocks, and writes each
// proven list as Verify does, then flushes. It is the settle's online backstop
// for blocks a copy stored with listed refs, such as a peer's answer: a
// block's own bytes under an authenticating transform name every child, so
// proving the front entry needs no walk from the roots.
//
// A proof only adds a hold, as Verify describes: the rebuild writes the union
// of the stored list and every named hash, and pushes the proven list's
// unverified children onto the front, an absent one included, so a child
// the stored list lacks is read through the full read chain before the flip. A block prove cannot prove, and one the Volume
// does not store, stays on the front and holds the flip.
//
// The reads run outside any transaction and the writes in the rebuild's
// batches, which take background admission, so a writer waits behind at most
// one batch. Resume at FrontProof.Next so blocks prove keeps refusing do not
// starve the rest of the front.
func (r *ListRebuild) ProveFront(
	ctx context.Context,
	blocks StoredBlockReader,
	prove ProveFunc,
	from []byte,
	limit uint64,
) (FrontProof, error) {
	// Read and prove each front block from from on.
	var res FrontProof
	next, err := r.eachFront(ctx, from, func(ref *block.BlockRef) (bool, error) {
		// Stop at the limit, declining this block.
		if res.Read+res.Absent == limit {
			return false, nil
		}

		// Read the stored bytes and list.
		stored, err := blocks.GetStoredBlock(ctx, ref)
		if err != nil {
			return false, err
		}
		if stored == nil {
			res.Absent++
			return true, nil
		}
		res.Read++

		// Prove the list from the bytes.
		named, ok, err := prove(ctx, ref, stored.Data, stored.Refs, stored.RefsSource.Recorded())
		if err != nil {
			return false, err
		}
		if !ok {
			res.Unproved++
			return true, nil
		}
		res.Proved++
		return true, r.VerifyNamedAs(ctx, ref, stored.Refs, named, "front proof")
	})
	if err != nil {
		return res, err
	}
	res.Next = next
	res.Rebuild, err = r.Flush(ctx)
	return res, err
}

// Add sums o, a later call's proof, into p: its counts and the rebuild's
// rewritten and dropped lists. Next becomes o's, where the calls resume.
func (p *FrontProof) Add(o *FrontProof) {
	// Sum the counts, and resume where o stopped.
	p.Read += o.Read
	p.Absent += o.Absent
	p.Proved += o.Proved
	p.Unproved += o.Unproved
	p.Rebuild.Rewritten += o.Rebuild.Rewritten
	p.Rebuild.Dropped += o.Rebuild.Dropped
	p.Next = o.Next
}
