package block

import "context"

// recordWriteLocked records a block written to inner. A written tombstone
// already released the block, so the block leaves the record.
//
// A superseded write may complete after its successor, which carries every ref
// it does and has already recorded them. Its narrower refs then join the
// record instead of replacing it, so no reference the successor wrote is lost.
// Caller holds bcast.
func (s *BufferedStore) recordWriteLocked(key string, ref *BlockRef, refs []*BlockRef, tombstone, superseded bool) {
	// Skip a store that records no writes, and drop a deleted block's record.
	if s.written == nil {
		return
	}
	if tombstone {
		delete(s.written, key)
		return
	}

	// Join a superseded write's refs to the record its successor made.
	if existing := s.written[key]; superseded && existing != nil {
		existing.refs = unionBlockRefs(existing.refs, refs)
		return
	}

	// Record the write with its own refs.
	s.written[key] = &writtenBlock{ref: ref.Clone(), refs: CloneBlockRefs(refs)}
}

// unionBlockRefs returns have followed by each ref of add that have lacks, in
// one pass over both lists.
func unionBlockRefs(have, add []*BlockRef) []*BlockRef {
	// Index the refs already held.
	seen := make(map[string]struct{}, len(have)+len(add))
	for _, r := range have {
		if k, err := marshalRefKey(r); err == nil {
			seen[k] = struct{}{}
		}
	}

	// Append each added ref the held refs lack.
	for _, r := range add {
		k, err := marshalRefKey(r)
		if err != nil {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		have = append(have, r.Clone())
	}
	return have
}

// ReleaseUnreached drops the staging ownership the inner store holds for each
// recorded block that roots do not reach through recorded references, then
// clears the record. Blocks of an abandoned write and blocks a later write
// replaced then survive only through another owner, such as a parent block
// written before this store existed.
//
// Call it once the writer is done: blocks still pending are not recorded, and
// a block released here is collectable by the next sweep. It waits for a drain
// in progress so the record includes the blocks that drain writes.
func (s *BufferedStore) ReleaseUnreached(ctx context.Context, roots ...*BlockRef) error {
	// Take the record after any drain in progress.
	release, err := s.drainMu.Lock(ctx)
	if err != nil {
		return err
	}
	var written map[string]*writtenBlock
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		written = s.written
		if written != nil {
			s.written = make(map[string]*writtenBlock)
		}
	})
	release()
	if len(written) == 0 {
		return nil
	}

	// Remove every recorded block the roots reach.
	stack := append([]*BlockRef(nil), roots...)
	for len(stack) != 0 {
		ref := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if ref.GetEmpty() {
			continue
		}
		key, err := marshalRefKey(ref)
		if err != nil {
			return err
		}
		blk, ok := written[key]
		if !ok {
			continue
		}
		delete(written, key)
		stack = append(stack, blk.refs...)
	}

	// Release the rest.
	unreached := make([]*BlockRef, 0, len(written))
	for _, blk := range written {
		unreached = append(unreached, blk.ref)
	}
	return ReleaseRoots(ctx, s.inner, unreached)
}
