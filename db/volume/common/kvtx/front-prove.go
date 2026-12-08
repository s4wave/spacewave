package kvtx

import (
	"context"
	"errors"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// frontProofLimit bounds the front blocks one ProveFront call reads, matching
// listRebuildBatch so each call flushes one full rebuild batch while still
// letting a collection loop return to live netting and frees between bursts.
const frontProofLimit = 4096

// frontProvers holds the provers of the Volume's settle front and where the
// next proof resumes. Each registered opener builds a block_gc.ProveFunc for
// one pass over the front, such as one per key the Volume's Spaces use, so
// its owner, not the Volume, keeps the keys and drops them on release.
type frontProvers struct {
	// mtx guards the fields below. One proof runs at a time under it.
	mtx sync.Mutex
	// open are the registered openers, by registration.
	open map[*frontOpener]struct{}
	// pass are the provers of the pass in progress, built at its start.
	pass []block_gc.ProveFunc
	// next is the front key the pass resumes at, nil at a pass's start.
	next []byte
}

// frontOpener is one registration of AddFrontProver.
type frontOpener struct {
	// open builds a prover for one pass over the front.
	open func(ctx context.Context) (block_gc.ProveFunc, error)
}

// AddFrontProver registers open, which builds a prover of the Volume's settle
// front for one pass over it, as block_gc.ProveFunc describes, and returns the
// func that releases it. Each pass opens every registered prover once and
// tries them in turn on each block, so a block a Space's key decodes is
// proven whichever Space registered first. A pass in progress keeps the
// provers it opened until it reaches the front's end.
func (v *Volume) AddFrontProver(open func(ctx context.Context) (block_gc.ProveFunc, error)) (release func()) {
	// Add the registration, and remove it on release.
	reg := &frontOpener{open: open}
	f := &v.fronts
	f.mtx.Lock()
	if f.open == nil {
		f.open = make(map[*frontOpener]struct{})
	}
	f.open[reg] = struct{}{}
	f.mtx.Unlock()
	return func() {
		f.mtx.Lock()
		delete(f.open, reg)
		f.mtx.Unlock()
	}
}

// ProveFront proves up to frontProofLimit blocks of the settle front with the
// registered provers, as block_gc.ListRebuild.ProveFront describes, resuming
// where the last call stopped. It returns a zero result when no prover is
// registered, when an adoption counts and when the old generation is not
// Open, since a rebuild then writes nothing. FrontProof.Next is nil once the
// call reached the front's end, and the next call starts a pass with freshly
// opened provers.
func (v *Volume) ProveFront(ctx context.Context) (block_gc.FrontProof, error) {
	// Run one proof at a time, and none without a prover.
	f := &v.fronts
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if !v.atomic || len(f.open) == 0 {
		f.pass, f.next = nil, nil
		return block_gc.FrontProof{}, nil
	}

	// Open the rebuild, which refuses a Volume an adoption counts or the
	// settle flipped.
	rebuild, err := v.OpenListRebuild(ctx)
	if errors.Is(err, block_gc.ErrListRebuildAdopting) || errors.Is(err, block_gc.ErrListsVerified) {
		f.pass, f.next = nil, nil
		return block_gc.FrontProof{}, nil
	}
	if err != nil {
		return block_gc.FrontProof{}, err
	}

	// Open the provers at a pass's start.
	if f.next == nil {
		f.pass = f.pass[:0]
		for reg := range f.open {
			prove, err := reg.open(ctx)
			if err != nil {
				return block_gc.FrontProof{}, err
			}
			if prove != nil {
				f.pass = append(f.pass, prove)
			}
		}
	}
	if len(f.pass) == 0 {
		return block_gc.FrontProof{}, nil
	}

	// Prove a slice of the front with the first prover that proves each
	// block, and resume after it next time.
	provers := f.pass
	prove := func(ctx context.Context, ref *block.BlockRef, data []byte, listed []*block.BlockRef, hasList bool) ([]*block.BlockRef, bool, error) {
		for _, p := range provers {
			refs, ok, err := p(ctx, ref, data, listed, hasList)
			if err != nil || ok {
				return refs, ok, err
			}
		}
		return nil, false, nil
	}
	res, err := rebuild.ProveFront(block.WithBackground(ctx), v, prove, f.next, frontProofLimit)
	if err != nil {
		return res, err
	}
	f.next = res.Next
	if f.next == nil {
		f.pass = nil
	}
	return res, nil
}
