package lookup_concurrent

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/conc"
	"github.com/aperturerobotics/util/refcount"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/bucket"
	lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/dex"
	"github.com/sirupsen/logrus"
)

// ControllerID is the id for the concurrent lookup controller.
const ControllerID = "hydra/lookup/concurrent"

// Version is the version of the concurrent implementation.
var Version = controller.MustParseVersion("0.0.1")

// LookupController implements the concurrent lookup controller.
type LookupController struct {
	// le is the logger.
	le *logrus.Entry
	// b is the bus.
	b bus.Bus
	// conf is the config.
	conf *Config

	// bucketHandleSetCtr contains the bucket handle set.
	bucketHandleSetCtr *ccontainer.CContainer[*[]bucket.BucketHandle]
	// fallbackBlockStoreRc is a refcount for the fallback block store.
	fallbackBlockStoreRc *refcount.RefCount[block_store.Store]
	// held holds the blocks the network sent under a subtree read that no
	// bucket handle kept, each until the walk reads it, as writeback describes.
	held *fillHold
}

// NewLookupController is the lookup controller constructor.
func NewLookupController(
	le *logrus.Entry,
	b bus.Bus,
	conf *Config,
) lookup.Controller {
	lc := &LookupController{
		le:                 le.WithField("bucket-id", conf.GetBucketConf().GetId()),
		b:                  b,
		conf:               conf,
		bucketHandleSetCtr: ccontainer.NewCContainer[*[]bucket.BucketHandle](nil),
		held:               newFillHold(fillHoldBytes),
	}
	if fallbackBlockStoreID := lc.conf.GetFallbackBlockStoreId(); fallbackBlockStoreID != "" {
		lc.fallbackBlockStoreRc = refcount.NewRefCount(
			nil,
			true,
			nil,
			nil,
			block_store.NewAccessBlockStoreViaBusFunc(b, fallbackBlockStoreID, false),
		)
	}
	return lc
}

// Execute executes the reconciler controller.
func (c *LookupController) Execute(ctx context.Context) error {
	if c.fallbackBlockStoreRc != nil {
		c.fallbackBlockStoreRc.SetContext(ctx)
	}
	return nil
}

// LookupBlock searches for a block using the bucket lookup controller.
// If lookup is disabled, will return an error.
func (c *LookupController) LookupBlock(
	rctx context.Context,
	ref *block.BlockRef,
	optf ...lookup.LookupBlockOption,
) ([]byte, bool, error) {
	res, err := c.lookupBlock(rctx, ref, false, optf...)
	if err != nil || res == nil {
		return nil, false, err
	}
	return res.Data, true, nil
}

// LookupStoredBlock searches for a block and its outgoing refs using the
// bucket lookup controller. RefsKnown is unset when the source that held the
// block could not supply its refs. Returns nil if not found.
func (c *LookupController) LookupStoredBlock(
	rctx context.Context,
	ref *block.BlockRef,
	optf ...lookup.LookupBlockOption,
) (*block.StoredBlock, error) {
	return c.lookupBlock(rctx, ref, true, optf...)
}

// lookupBlock reads a block from the bucket handles, then the fallback store
// and the network. Handle reads include refs when withRefs is set. Misses
// always ask for refs, so the write-back can record the block's edges.
// Returns nil when the block is not found.
func (c *LookupController) lookupBlock(
	rctx context.Context,
	ref *block.BlockRef,
	withRefs bool,
	optf ...lookup.LookupBlockOption,
) (retRes *block.StoredBlock, retErr error) {
	// Validate the block reference before searching the bucket handles.
	opts := lookup.NewLookupBlockOpts(optf...)
	if ref.GetEmpty() {
		return nil, block.ErrEmptyBlockRef
	}

	// apply lookup timeout
	timeoutDur := opts.Timeout
	if timeoutDur == 0 {
		timeoutDur, _ = c.conf.ParseLookupTimeoutDur()
	}
	var reqCtx context.Context
	var reqCtxCancel context.CancelFunc
	if timeoutDur > 0 {
		reqCtx, reqCtxCancel = context.WithTimeout(rctx, timeoutDur)
	} else {
		reqCtx, reqCtxCancel = context.WithCancel(rctx)
	}
	defer reqCtxCancel()

	// if timeout not found is set, transform DeadlineExceeded to not found.
	if opts.TimeoutNotFound {
		defer func() {
			if errors.Is(retErr, context.DeadlineExceeded) {
				retRes, retErr = nil, nil
			}
		}()
	}

	// acquire handles
	bh, err := c.getBucketHandles(reqCtx)
	if err != nil {
		return nil, err
	}
	if len(bh) == 0 {
		return nil, errors.Wrap(bucket.ErrBucketNotFound, c.conf.GetBucketConf().GetId())
	}

	// Attach the block reference to lookup diagnostics.
	le := func() *logrus.Entry {
		return c.le.WithField("ref", ref.MarshalString())
	}

	// fast path: one bucket handle
	if len(bh) == 1 {
		res, err := block.ReadStoredBlock(reqCtx, bh[0].GetBucket(), ref, withRefs)
		if err != nil {
			if err != context.Canceled {
				le().WithError(err).Warn("unable to lookup ref")
			}
			return nil, err
		}
		if res == nil {
			return c.lookupMissing(reqCtx, bh, ref, opts)
		}
		return res, nil
	}

	// Derive a lookup context canceled on first hit or error.
	lookupCtx, cancelLookup := context.WithCancel(reqCtx)
	defer cancelLookup()

	// Lock the broadcast state and prepare the bucket read queue.
	var bcast broadcast.Broadcast
	var rres *block.StoredBlock
	var rerr error
	var waitCh <-chan struct{}
	locked := bcast.Lock()
	var running int
	queue := make([]func(), 0, len(bh))
	for _, h := range bh {
		// Exclude handles whose buckets no longer exist.
		if !h.GetExists() {
			continue
		}

		// Count the bucket read and queue its completion callback.
		running++
		queue = append(queue, func() {
			// Read the bucket block before publishing its result.
			res, err := block.ReadStoredBlock(lookupCtx, h.GetBucket(), ref, withRefs)

			// Publish the bucket result and notify waiting readers under the lock.
			l := bcast.Lock()

			// Retain the first block and prioritize substantive lookup errors.
			if err != nil {
				// Ignore cancellation errors once a result or error is recorded,
				// and otherwise prefer non-cancellation errors.
				if rres == nil && (rerr == nil || err != context.Canceled) {
					rerr = err
				}
			} else if res != nil && rres == nil {
				rres = res
			}

			// Wake the lookup and cancel losing reads when a result arrives
			// or all bucket reads finish.
			running--
			done := rerr != nil || rres != nil
			if running == 0 || done {
				l.Broadcast()
			}
			l.Unlock()
			if done {
				cancelLookup()
			}
		})
	}

	// Start the queued bucket reads concurrently.
	for _, fn := range queue {
		go fn()
	}

	// Subscribe to bucket read completion before releasing the lock.
	if running != 0 {
		waitCh = locked.WaitCh()
	}
	locked.Unlock()

	// Wait for a result, an error, or every bucket read to finish.
	if waitCh != nil {
		select {
		case <-reqCtx.Done():
			return nil, reqCtx.Err()
		case <-waitCh:
		}
	}

	// Copy the outcome under the lock because remaining reads may still publish.
	var res *block.StoredBlock
	locked = bcast.Lock()
	res, err = rres, rerr
	locked.Unlock()

	// Return a winning block hit even if a losing read canceled concurrently.
	if res != nil {
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	return c.lookupMissing(reqCtx, bh, ref, opts)
}

// lookupMissing reads a block that no bucket handle holds from the blocks
// held for a walk, then the fallback store, then the network, and writes a
// hit back to the bucket handles, with the blocks under it the network sent.
func (c *LookupController) lookupMissing(
	reqCtx context.Context,
	bh []bucket.BucketHandle,
	ref *block.BlockRef,
	opts *lookup.LookupBlockOpts,
) (*block.StoredBlock, error) {
	// Report the bucket miss when verbose diagnostics are enabled.
	if c.conf.GetVerbose() {
		c.le.WithField("ref", ref.MarshalString()).
			Debugf("ref not found against %d handles", len(bh))
	}

	// Serve a block an earlier subtree read brought in. The buckets dropped
	// its fill then, so it is written back once the reader decodes it.
	if res := c.held.take(ref); res != nil {
		c.keepDecoded(reqCtx, ref, res)
		return res, nil
	}

	// Search the fallback block store after the bucket handles miss.
	var res *block.StoredBlock
	if c.fallbackBlockStoreRc != nil {
		// Acquire the fallback block store for the missing reference.
		fallbackBlockStore, fallbackBlockStoreRef, err := c.fallbackBlockStoreRc.Wait(reqCtx)
		if err != nil {
			return nil, err
		}

		// Read the fallback block and release the store reference.
		res, err = fallbackBlockStore.GetStoredBlock(reqCtx, ref)
		fallbackBlockStoreRef.Release()
		if err != nil {
			return nil, err
		}
	}

	// Search the network when local sources miss and network lookup is allowed.
	var subtree []*block.PutBatchEntry
	if res == nil && !opts.LocalOnly {
		notFoundBehavior := c.conf.GetNotFoundBehavior()
		wait := notFoundBehavior == NotFoundBehavior_NotFoundBehavior_LOOKUP_DIRECTIVE_WAIT
		if wait || notFoundBehavior == NotFoundBehavior_NotFoundBehavior_LOOKUP_DIRECTIVE {
			var err error
			res, subtree, err = c.lookupWithDirective(reqCtx, ref, wait)
			if err != nil {
				return nil, err
			}
		}
	}

	// Write the recovered block and its edges back to the bucket handles.
	if res != nil {
		c.writeback(reqCtx, bh, ref, res, subtree)
	}
	return res, nil
}

// writeback writes a block found outside the bucket handles back to them
// with its refs, together with subtree, the blocks under it the network sent,
// as one batch per bucket. The copies are cache fills: they take no bucket
// ownership, so the collector removes them unless a retained root reaches
// them.
//
// The source only listed the refs of each block, as block.RefsSource.Asserted
// describes, and a bucket that keeps liveness drops such a fill of a block
// whose child list it has not marked. A block no bucket kept is filled again
// with the refs its reader decodes: ref's through block.KeepDecodedRefs, and
// each subtree block from held, which serves the walk's read of it without
// the network. A block whose refs the source does not know is never filled
// as listed, so a bucket never holds a block whose edges were lost; it is
// kept by its decode alone. A read that decodes nothing, such as a copy of
// the bytes, leaves the buckets without the blocks they dropped.
func (c *LookupController) writeback(
	reqCtx context.Context,
	bh []bucket.BucketHandle,
	ref *block.BlockRef,
	res *block.StoredBlock,
	subtree []*block.PutBatchEntry,
) {
	// Leave the buckets as they are when write-back is off.
	if !c.writesBack() {
		return
	}

	// Fill the buckets with the block, when its refs are known, and the
	// blocks under it. The buckets share the entries, which they only read.
	entries := make([]*block.PutBatchEntry, 0, 1+len(subtree))
	if res.RefsSource.Recorded() {
		entries = append(entries, res.PutBatchEntry(ref.Clone()))
	}
	listed := len(entries)
	entries = append(entries, subtree...)
	kept, err := c.fillBuckets(reqCtx, bh, entries)
	if err != nil {
		c.le.WithField("ref", ref.MarshalString()).
			WithError(err).
			Warn("unable to write-back block")
	}

	// Stop when no bucket could take a block: there is nowhere to keep one.
	if kept == nil {
		return
	}

	// Hold each subtree block no bucket kept for the walk's read of it.
	for i, e := range subtree {
		if !kept[listed+i] {
			c.held.put(e.Ref, &block.StoredBlock{Data: e.Data, Refs: e.Refs, RefsSource: block.RefsListed})
		}
	}

	// Fill the block again with its decoded refs when no bucket kept it.
	if listed == 0 || !kept[0] {
		c.keepDecoded(reqCtx, ref, res)
	}

	// Report a block the buckets gained.
	if c.conf.GetVerbose() && listed != 0 && kept[0] {
		c.le.WithField("ref", ref.MarshalString()).Debug("wrote-back block")
	}
}

// keepDecoded asks the reader of ref on reqCtx to fill the bucket handles
// with the block once it decodes it, with the refs it decodes, as
// block.KeepDecodedRefs describes. The fill runs on the reader's goroutine
// after its read returns, as the write-back of a listed block runs inside the
// read. A failed fill leaves the block to its next read.
func (c *LookupController) keepDecoded(reqCtx context.Context, ref *block.BlockRef, res *block.StoredBlock) {
	ref = ref.Clone()
	block.KeepDecodedRefs(reqCtx, ref, res, func(ctx context.Context, decoded *block.StoredBlock) {
		// Fill the handles the set holds now: the read's own may be gone.
		// The read found the set, so this never waits for one.
		bhp := c.bucketHandleSetCtr.GetValue()
		if bhp == nil {
			return
		}
		bh := *bhp

		// The refs are asserted, so every bucket keeps the block.
		entry := decoded.PutBatchEntry(ref)
		if _, err := c.fillBuckets(ctx, bh, []*block.PutBatchEntry{entry}); err != nil {
			c.le.WithField("ref", ref.MarshalString()).
				WithError(err).
				Warn("unable to write-back decoded block")
		}
	})
}

// fillBuckets writes entries as cache fills to every bucket handle that can
// receive a block, one batch per bucket, and reports for each entry whether a
// bucket has it now: stored by the fill, or held before it. It returns nil
// when no bucket can receive a block or the writes did not finish, and the
// last write failure with the result of the buckets that did not fail.
func (c *LookupController) fillBuckets(ctx context.Context, bh []bucket.BucketHandle, entries []*block.PutBatchEntry) ([]bool, error) {
	// Mark each entry a cache fill.
	if len(entries) == 0 {
		return nil, nil
	}
	for _, e := range entries {
		e.CacheFill = true
	}

	// Queue a write for each bucket handle that can receive the blocks.
	var mtx sync.Mutex
	var lastErr error
	kept := make([]bool, len(entries))
	doFns := make([]func(), 0, len(bh))
	for _, h := range bh {
		if !h.GetExists() || h.GetBucket() == nil {
			continue
		}
		doFns = append(doFns, func() {
			// A bucket that drops fills, as block.ErrRefsUnknown describes,
			// names the dropped entries of a batch and stores the rest.
			_, werr := h.GetBucket().PutBlockBatch(ctx, entries)
			var dropped *block.FillsDroppedError
			var skip []int
			switch {
			case errors.As(werr, &dropped):
				skip = dropped.At
			case errors.Is(werr, block.ErrRefsUnknown):
				return
			case werr != nil:
				mtx.Lock()
				lastErr = werr
				mtx.Unlock()
				return
			}

			// Record the entries this bucket has.
			mtx.Lock()
			defer mtx.Unlock()
			for i := range kept {
				if len(skip) != 0 && skip[0] == i {
					skip = skip[1:]
					continue
				}
				kept[i] = true
			}
		})
	}
	if len(doFns) == 0 {
		return nil, nil
	}

	// Complete the queued bucket writes before reading their outcomes.
	q := conc.NewConcurrentQueue(runtime.NumCPU(), doFns...)
	if err := q.WaitIdle(ctx, nil); err != nil {
		return nil, err
	}
	mtx.Lock()
	defer mtx.Unlock()
	return kept, lastErr
}

// LookupBlockExistsBatch checks whether each block exists using local block
// stores when LocalOnly is set.
func (c *LookupController) LookupBlockExistsBatch(
	rctx context.Context,
	refs []*block.BlockRef,
	optf ...lookup.LookupBlockOption,
) (retFound []bool, retErr error) {
	// Validate the requested references and allocate their existence results.
	opts := lookup.NewLookupBlockOpts(optf...)
	retFound = make([]bool, len(refs))
	for _, ref := range refs {
		if ref.GetEmpty() {
			return nil, block.ErrEmptyBlockRef
		}
	}
	if len(refs) == 0 {
		return retFound, nil
	}

	// Use individual lookups when the batch may search network sources.
	if !opts.LocalOnly {
		for i, ref := range refs {
			// Resolve the block and preserve its existence at the requested position.
			_, found, err := c.LookupBlock(rctx, ref, optf...)
			if err != nil {
				return nil, err
			}
			retFound[i] = found
		}
		return retFound, nil
	}

	// Bound local batch reads by the configured lookup deadline.
	var reqCtx context.Context
	var reqCtxCancel context.CancelFunc
	timeoutDur := opts.Timeout
	if timeoutDur == 0 {
		timeoutDur, _ = c.conf.ParseLookupTimeoutDur()
	}
	if timeoutDur > 0 {
		reqCtx, reqCtxCancel = context.WithTimeout(rctx, timeoutDur)
	} else {
		reqCtx, reqCtxCancel = context.WithCancel(rctx)
	}
	defer reqCtxCancel()

	// Convert an expired batch lookup into missing-reference results if requested.
	if opts.TimeoutNotFound {
		defer func() {
			if errors.Is(retErr, context.DeadlineExceeded) {
				retErr = nil
				retFound = make([]bool, len(refs))
			}
		}()
	}

	// Acquire the bucket handles that serve the requested references.
	bh, err := c.getBucketHandles(reqCtx)
	if err != nil {
		return nil, err
	}
	if len(bh) == 0 {
		return nil, errors.Wrap(bucket.ErrBucketNotFound, c.conf.GetBucketConf().GetId())
	}

	// Merge existence results from every available bucket.
	for _, h := range bh {
		// Exclude bucket handles that cannot serve local reads.
		if !h.GetExists() || h.GetBucket() == nil {
			continue
		}

		// Read and validate the bucket batch before merging its results.
		found, err := h.GetBucket().GetBlockExistsBatch(reqCtx, refs)
		if err != nil {
			return nil, err
		}
		if len(found) != len(refs) {
			return nil, errors.Errorf("bucket exists batch returned %d results for %d refs", len(found), len(refs))
		}

		// Preserve a hit from any bucket for each requested reference.
		for i, ok := range found {
			retFound[i] = retFound[i] || ok
		}
	}

	// Check the fallback store for references absent from every bucket.
	if c.fallbackBlockStoreRc != nil {
		// Collect missing references with their positions in the requested batch.
		var missingRefs []*block.BlockRef
		var missingIdx []int
		for i, found := range retFound {
			if !found {
				missingRefs = append(missingRefs, refs[i])
				missingIdx = append(missingIdx, i)
			}
		}

		// Read missing-reference existence from the fallback store.
		if len(missingRefs) != 0 {
			// Acquire the fallback store for the missing-reference batch.
			fallbackBlockStore, fallbackBlockStoreRef, err := c.fallbackBlockStoreRc.Wait(reqCtx)
			if err != nil {
				return nil, err
			}

			// Read and validate the fallback batch before mapping its results.
			found, err := fallbackBlockStore.GetBlockExistsBatch(reqCtx, missingRefs)
			fallbackBlockStoreRef.Release()
			if err != nil {
				return nil, err
			}
			if len(found) != len(missingRefs) {
				return nil, errors.Errorf("fallback exists batch returned %d results for %d refs", len(found), len(missingRefs))
			}

			// Map fallback hits back to the original reference positions.
			for i, ok := range found {
				retFound[missingIdx[i]] = ok
			}
		}
	}

	return retFound, nil
}

// PutBlock writes a block using the bucket lookup controller.
// The behavior of the write-back is configured in the lookup controller.
// If lookup is disabled, will return an error.
func (c *LookupController) PutBlock(
	reqCtx context.Context,
	data []byte, opts *block.PutOpts,
) ([]*bucket.ObjectRef, bool, error) {
	switch c.conf.GetPutBlockBehavior() {
	case PutBlockBehavior_PutBlockBehavior_ALL:
		return c.putBlockAllVolumes(reqCtx, data, opts)
	default:
		return nil, false, block_store.ErrReadOnly
	}
}

// putBlockAllVolumes implements PutBlockBehavior_PutBlockBehavior_ALL.
func (c *LookupController) putBlockAllVolumes(
	rctx context.Context,
	data []byte,
	opts *block.PutOpts,
) ([]*bucket.ObjectRef, bool, error) {
	// Keep bucket writes within a context canceled when this request returns.
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()

	// Acquire the bucket handles and a channel for their write results.
	bucketHandles, err := c.getBucketHandles(ctx)
	if err != nil {
		return nil, false, err
	}
	type res struct {
		err error
		ex  bool
		e   *block.BlockRef
		b   string
	}
	resCh := make(chan *res)

	// Write the block only to handles whose buckets still exist.
	putBlockFn := func(h bucket.BucketHandle) (bres *block.BlockRef, existed bool, berr error) {
		if !h.GetExists() {
			return nil, false, nil
		}
		return h.GetBucket().PutBlock(ctx, data, opts)
	}

	// Start one block write for every existing bucket handle.
	var br int
	for _, h := range bucketHandles {
		// Exclude bucket handles that no longer exist.
		if !h.GetExists() {
			continue
		}

		// Count this bucket write and deliver its result unless canceled.
		br++
		go func(h bucket.BucketHandle) {
			// Write the bucket block before forwarding its result to the request.
			bres, existed, berr := putBlockFn(h)
			select {
			case <-ctx.Done():
				return
			case resCh <- &res{
				err: berr,
				e:   bres,
				ex:  existed,
				b:   h.GetID(),
			}:
			}
		}(h)
	}

	// A write no bucket took must not read as a stored block.
	if br == 0 {
		return nil, false, errors.Wrap(bucket.ErrBucketNotFound, c.conf.GetBucketConf().GetId())
	}

	// Gather bucket references and retain the first write failure.
	var rerr error
	refs := make([]*bucket.ObjectRef, 0, br)
	allExisted := true
	for i := 0; i < br; i++ {
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case res := <-resCh:
			if res.err != nil {
				if rerr == nil {
					rerr = res.err
				}
			} else if res.e != nil && !res.e.GetEmpty() {
				refs = append(refs, &bucket.ObjectRef{
					RootRef:  res.e,
					BucketId: res.b,
				})
				if !res.ex {
					allExisted = false
				}
			}
		}
	}
	return refs, allExisted, rerr
}

// holdsBlocks reports for each ref whether a bucket handle or the hold has its
// block, so a subtree answer leaves out what this side need not be sent.
func (c *LookupController) holdsBlocks(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Ask the bucket handles.
	has, err := c.LookupBlockExistsBatch(ctx, refs, lookup.WithLocalOnly())
	if err != nil {
		return nil, err
	}

	// Count the blocks held for the walk.
	for i, ref := range refs {
		has[i] = has[i] || c.held.holds(ref)
	}
	return has, nil
}

// writesBack reports whether blocks found outside the bucket handles are
// written back to them.
func (c *LookupController) writesBack() bool {
	return c.conf.GetWritebackBehavior() == WritebackBehavior_WritebackBehavior_ALL
}

// subtreeLookupBytes is the block data a subtree read asks the network for
// under a missing block, the most a DEX peer answers one request with.
const subtreeLookupBytes = 4 << 20

// lookupWithDirective uses the dex directive to lookup a block. A subtree
// read that writes back also asks for the blocks under the requested block
// that the bucket handles lack, and returns those the network sent.
func (c *LookupController) lookupWithDirective(reqCtx context.Context, ref *block.BlockRef, wait bool) (*block.StoredBlock, []*block.PutBatchEntry, error) {
	// Build a network lookup directive for the configured bucket.
	bucketID := c.conf.GetBucketConf().GetId()
	dir := dex.NewLookupBlockFromNetwork(bucketID, ref)
	if block.IsSubtreeRead(reqCtx) && c.writesBack() {
		dir = dex.NewLookupSubtreeFromNetwork(bucketID, ref, subtreeLookupBytes, c.holdsBlocks)
	}

	// End idle network demand once a missing block has been reported.
	var notFoundSeen atomic.Bool
	var idle atomic.Bool
	var idleCb bus.ExecIdleCallback = func(isIdle bool, errs []error) (cwait bool, err error) {
		// Keep network demand active while resolvers still have work.
		if !isIdle {
			return true, nil
		}

		// Combine resolver idleness with the requested wait and observed misses.
		idle.Store(true)
		cwait, err = bus.ReturnIfIdle(!wait)(isIdle, errs)
		if cwait && err == nil && notFoundSeen.Load() {
			// Do not wait if the lookup saw not-found or an error.
			cwait = false
		}
		return cwait, err
	}

	// Wait for a network block or a terminal lookup result.
	lval, _, aref, err := bus.ExecWaitValue(
		reqCtx,
		c.b,
		dir,
		idleCb,
		nil,
		func(val dex.LookupBlockFromNetworkValue) (bool, error) {
			// if IgnoreNotFound is set in the lookup controller: prevents
			// resolving the directive with a not-found result.
			if err := val.GetError(); err != nil && !errors.Is(err, block.ErrNotFound) {
				return true, err
			}

			// Record network misses so idle demand can complete without a block.
			if len(val.GetData()) == 0 {
				notFoundSeen.Store(true)

				// If idle=true was already seen and not-found
				// is returned, return not-found immediately.
				return idle.Load(), nil
			}
			return true, nil
		},
	)
	if aref != nil {
		aref.Release()
	}

	// Reject network lookup failures and missing block data.
	if err != nil || lval == nil {
		return nil, nil, err
	}
	if err := lval.GetError(); err != nil {
		return nil, nil, err
	}
	if len(lval.GetData()) == 0 {
		return nil, nil, nil
	}
	return &block.StoredBlock{
		Data:       lval.GetData(),
		Refs:       lval.GetRefs(),
		RefsSource: block.ListedIf(lval.GetRefsKnown()),
	}, lval.GetSubtree(), nil
}

// getBucketHandles waits for the bucket handle set.
func (c *LookupController) getBucketHandles(ctx context.Context) ([]bucket.BucketHandle, error) {
	valptr, err := c.bucketHandleSetCtr.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	return *valptr, nil
}

// PushBucketHandles pushes the bucket handle list that the controller may use
// to service requests. The controller should wait for PushBucketHandles before
// beginning to service requests. The bucket handles pushed should always have
// GetExists() == true.
func (c *LookupController) PushBucketHandles(ctx context.Context, handles []bucket.BucketHandle) {
	c.bucketHandleSetCtr.SetValue(&handles)
}

// GetControllerInfo returns controller information.
func (c *LookupController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"bucket lookup "+c.conf.GetBucketConf().GetId(),
	)
}

// HandleDirective asks if the handler can resolve the directive.
// If the handler can resolve the directive, HandleDirective returns a resolver.
// Otherwise, HandleDirective returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
// The context passed is canceled when the directive instance expires.
func (c *LookupController) HandleDirective(
	ctx context.Context,
	i directive.Instance,
) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
func (c *LookupController) Close() error {
	return nil
}

// _ is a type assertion
var _ lookup.Controller = (*LookupController)(nil)
