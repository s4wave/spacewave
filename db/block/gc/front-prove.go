package block_gc

import (
	"bytes"
	"context"
	"runtime"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/s4wave/spacewave/db/block"
)

// frontProofChunk bounds how many front blocks one worker reads in a single
// batch snapshot before decoding and proving them in parallel.
const frontProofChunk = 32

// frontProofMaxWorkers caps how many background workers ProveFront runs so
// online proving gets NVMe queue depth and multi-core decryption without
// crowding foreground work.
const frontProofMaxWorkers = 8

// ProveFunc proves the child list of one block from its stored bytes data,
// given the refs its stored list names, listed, and whether it has a list,
// hasList. It returns the hashes the bytes name outside listed and true, or
// false when the bytes cannot show the list is complete, as refscan.Prove
// describes. The proven list is listed plus every named hash, as
// ListRebuild.VerifyNamedAs describes.
type ProveFunc func(ctx context.Context, ref *block.BlockRef, data []byte, listed []*block.BlockRef, hasList bool) (named []*block.BlockRef, ok bool, err error)

// FrontWalkFunc advances one bounded slice (up to budget) of a typed graph
// walk into rebuild, proving lists that blind AEAD byte-proving cannot decode
// (such as unencrypted gzip manifests/blobs, plain-proto root blocks, or
// per-object transforms) and demoting held-only edges on format 13.
// FrontProof.Next is non-nil while more walk work remains in this pass.
type FrontWalkFunc func(ctx context.Context, rebuild *ListRebuild, budget time.Duration) (FrontProof, error)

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
	// AbsentRefs names the absent blocks this call met. Add leaves it alone.
	AbsentRefs []*block.BlockRef
	// Missing totals the absent blocks of a whole pass over the front, on the
	// call that ends the pass, and is nil on every other call.
	Missing *FrontMissing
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

// frontProofOutcome holds one block's read and proof result from a worker.
type frontProofOutcome struct {
	absent   bool
	proved   bool
	unproved bool
	listed   []*block.BlockRef
	named    []*block.BlockRef
}

// readFrontBatch reads up to limit front block refs starting at from in slices
// of sliceRecords keys, returning the refs and the key to resume at (nil when
// the front's end was reached).
func (r *ListRebuild) readFrontBatch(ctx context.Context, from []byte, limit uint64) ([]*block.BlockRef, []byte, error) {
	// Return early when no blocks are requested.
	if limit == 0 {
		return nil, from, nil
	}

	// Scan front keys in slices until limit is reached or the front ends.
	var refs []*block.BlockRef
	for uint64(len(refs)) < limit {
		need := min(limit-uint64(len(refs)), uint64(sliceRecords))
		var next []byte
		var keys [][]byte
		err := r.store.View(ctx, func(rec *Records) error {
			next, keys = nil, keys[:0]
			return rec.scan(ctx, rec.key(kindFront), from, func(key []byte, _ func() ([]byte, error)) (bool, error) {
				if uint64(len(keys)) == need {
					next = bytes.Clone(key)
					return false, nil
				}
				keys = append(keys, bytes.Clone(key))
				return true, nil
			})
		})
		if err != nil {
			return nil, nil, err
		}
		for _, key := range keys {
			ref, _, err := ParseBlockKey(key)
			if err != nil {
				return nil, nil, err
			}
			refs = append(refs, ref)
		}
		if next == nil || uint64(len(refs)) == limit {
			return refs, next, nil
		}
		from = next
	}
	return refs, nil, nil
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
// The reads and proofs run in bounded parallel chunks outside any write
// transaction, and the writes run in the rebuild's batches, which take
// background admission, so a writer waits behind at most one batch. Resume at
// FrontProof.Next so blocks prove keeps refusing do not starve the rest of
// the front.
func (r *ListRebuild) ProveFront(
	ctx context.Context,
	blocks StoredBlockReader,
	prove ProveFunc,
	from []byte,
	limit uint64,
) (FrontProof, error) {
	// Read up to limit front keys and the resume key.
	refs, next, err := r.readFrontBatch(ctx, from, limit)
	if err != nil || len(refs) == 0 {
		return FrontProof{Next: next}, err
	}

	// Read stored blocks in batched chunks and prove them in parallel.
	outcomes := make([]frontProofOutcome, len(refs))
	batcher, hasBatcher := blocks.(block.StoredBlockBatcher)
	workers := min(max(runtime.GOMAXPROCS(0), 1), frontProofMaxWorkers)
	if chunks := (len(refs) + frontProofChunk - 1) / frontProofChunk; chunks < workers {
		workers = chunks
	}
	var cursor atomic.Int64
	eg, egCtx := errgroup.WithContext(ctx)
	for range workers {
		eg.Go(func() error {
			fetched := make([]*block.StoredBlock, frontProofChunk)
			for {
				if egCtx.Err() != nil {
					return egCtx.Err()
				}
				lo := int(cursor.Add(frontProofChunk) - frontProofChunk)
				if lo >= len(refs) {
					return nil
				}
				hi := min(lo+frontProofChunk, len(refs))
				chunk := refs[lo:hi]
				buf := fetched[:len(chunk)]
				clear(buf)

				// Fetch the chunk in one batch snapshot when supported.
				if hasBatcher {
					if err := batcher.GetStoredBlockBatch(egCtx, chunk, func(i int, stored *block.StoredBlock, err error) error {
						if err != nil {
							return err
						}
						buf[i] = stored
						return nil
					}); err != nil {
						return err
					}
				} else {
					for i, ref := range chunk {
						stored, err := blocks.GetStoredBlock(egCtx, ref)
						if err != nil {
							return err
						}
						buf[i] = stored
					}
				}

				// Prove each stored block outside the read snapshot.
				for i, stored := range buf {
					if stored == nil {
						outcomes[lo+i].absent = true
						continue
					}
					named, ok, err := prove(egCtx, chunk[i], stored.Data, stored.Refs, stored.RefsSource.Recorded())
					if err != nil {
						return err
					}
					if !ok {
						outcomes[lo+i].unproved = true
						continue
					}
					outcomes[lo+i] = frontProofOutcome{
						proved: true,
						listed: stored.Refs,
						named:  named,
					}
				}
			}
		})
	}
	if err := eg.Wait(); err != nil {
		return FrontProof{}, err
	}

	// Tally the outcomes and queue the proved lists in key order.
	res := FrontProof{Next: next}
	for i, o := range outcomes {
		if o.absent {
			res.Absent++
			res.AbsentRefs = append(res.AbsentRefs, refs[i])
			continue
		}
		res.Read++
		if o.unproved {
			res.Unproved++
			continue
		}
		if o.proved {
			res.Proved++
			if err := r.VerifyNamedAs(ctx, refs[i], o.listed, o.named, "front proof"); err != nil {
				return res, err
			}
		}
	}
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
