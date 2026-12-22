package kvtx

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	"github.com/s4wave/spacewave/db/volume"
)

// Collect runs one collection pass of the Volume, as block_gc.Collector
// describes: it renews the process lease and carries its deferred
// releases, releases lapsed leases, nets the logs and, when the store
// Config turns frees on and the Volume is adopted, frees what lost its last
// holder. A Volume without atomic commits keeps no liveness and collects
// nothing.
func (v *Volume) Collect(ctx context.Context) (block_gc.CollectResult, error) {
	// A Volume without atomic commits collects nothing.
	if v.collector == nil {
		return block_gc.CollectResult{}, nil
	}

	// Renew the process lease first, so after a stall longer than the lease
	// the pass releases no root this process still holds, then carry the deferred
	// releases of pins and stages, so the pass sees what this process
	// released, then collect.
	ctx = block.WithBackground(ctx)
	if _, err := v.renewRoots(ctx, false); err != nil {
		return block_gc.CollectResult{}, err
	}
	if err := v.withDirectAtomic(ctx, nil); err != nil {
		return block_gc.CollectResult{}, err
	}
	return v.collector.Collect(ctx)
}

// collectorStore runs the collector's transactions in the Volume's physical
// transaction domain.
type collectorStore struct {
	// v is the Volume.
	v *Volume
}

// Update runs fn in one direct physical transaction.
func (s collectorStore) Update(ctx context.Context, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	return s.v.withDirectAtomic(ctx, func(p *physicalTx) error {
		return fn(p.rec, p.blocks)
	})
}

// UpdateUpkeep runs fn in one direct physical transaction the store may open
// optimistically, as block_gc.UpkeepUpdater describes: the adoption's count
// slices, the list rebuild's transactions and the collector's run build, root
// seeding and down log seeding read without the store's writer and hold it only
// to commit, until repeated conflicts, as withDirectUpkeep describes. It carries
// no deferred edits, as withDirectOptimistic describes; Collect carries them
// before each pass.
func (s collectorStore) UpdateUpkeep(ctx context.Context, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	return s.v.withDirectUpkeep(ctx, func(p *physicalTx) error {
		return fn(p.rec, p.blocks)
	})
}

// adoptLogInterval is the longest an adoption in progress goes unreported.
const adoptLogInterval = time.Minute

// backgroundAdoptKey marks a context running background adoption so PaceAdopt
// bounds its CPU duty cycle without slowing synchronous Adopt callers.
type backgroundAdoptKey struct{}

// withBackgroundAdopt marks ctx as a background adoption pass.
func withBackgroundAdopt(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundAdoptKey{}, true)
}

// isBackgroundAdopt reports whether ctx runs background adoption.
func isBackgroundAdopt(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundAdoptKey{}).(bool)
	return v
}

const (
	// adoptPaceMin is the shortest pause between background adoption slices.
	adoptPaceMin = 2 * time.Millisecond
	// adoptPaceWriterMin is the shortest pause when foreground writers wait.
	adoptPaceWriterMin = 10 * time.Millisecond
	// adoptPaceMax caps the pause between background slices so progress continues.
	adoptPaceMax = 50 * time.Millisecond
)

// PaceAdopt bounds background adoption CPU and yields to waiting foreground
// writers between slices while preserving forward progress.
func (s collectorStore) PaceAdopt(ctx context.Context, took time.Duration) error {
	// Choose the inter-slice pause from background mode and waiting writers.
	bg := isBackgroundAdopt(ctx)
	waiting := s.v.WritersWaiting()
	var wait time.Duration
	switch {
	case bg && waiting:
		wait = min(max(2*took, adoptPaceWriterMin), adoptPaceMax)
	case bg:
		wait = min(max(took, adoptPaceMin), adoptPaceMax)
	case waiting:
		wait = time.Millisecond
	default:
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// AdoptStrictListless reports whether the Volume's adoptions refuse every
// holder of a block stored without a child list, as the store config's
// AdoptStrictListless sets.
func (s collectorStore) AdoptStrictListless() bool {
	return s.v.adoptStrictListless
}

// UpkeepSliceBudget returns how long each adoption slice and list rebuild
// transaction may hold the writer, the Volume's slice budget.
func (s collectorStore) UpkeepSliceBudget() time.Duration {
	return s.v.sliceBudget
}

// AdoptProgress logs an adoption in progress once an interval, so a Volume
// that adopts for hours shows its pass and how far it has come. One adoption
// runs at a time, under adoptMu, which guards adoptLogged.
func (s collectorStore) AdoptProgress(p block_gc.AdoptProgress) {
	// Rate-limit progress logs to once per adoptLogInterval.
	v, now := s.v, time.Now()
	if v.le == nil || now.Sub(v.adoptLogged) < adoptLogInterval {
		return
	}
	v.adoptLogged = now
	phase := p.Phase.String()
	if p.Clearing {
		phase = "CLEAR"
	}
	v.le.
		WithField("phase", phase).
		WithField("slices", p.Slices).
		WithField("blocks", p.Blocks).
		WithField("queued", p.Queued).
		Info("adopting the volume")
}

// View runs fn in one read snapshot of the liveness records.
func (s collectorStore) View(ctx context.Context, fn func(rec *block_gc.Records) error) error {
	return s.v.readRecords(ctx, fn)
}

// ViewBlocks reads records and raw block existence in one physical snapshot.
func (s collectorStore) ViewBlocks(ctx context.Context, fn func(rec *block_gc.Records, blocks block.StoreOps) error) error {
	// Open one reader shared by the liveness and block views.
	tx, err := s.v.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	if btx, ok := tx.(BlockTx); ok {
		return fn(OpenRecords(tx), btx.GetBlockStore())
	}
	return fn(OpenRecords(tx), block_store_kvtx.NewKVTxBlock(s.v.kvKey, kvtx.NewTxStore(tx), s.v.GetHashType()))
}

// BlockStored reports whether the Volume holds the bytes of ref, unmarked or
// not: the collector asks of bytes, not of a list.
func (s collectorStore) BlockStored(ctx context.Context, ref *block.BlockRef) (bool, error) {
	return s.v.Store.GetBlockExists(ctx, ref)
}

// GetBlock reads the bytes of ref, verified against ref, for an audit walk
// that reads bytes.
func (s collectorStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	return s.v.Store.GetBlock(ctx, ref)
}

// ScanBlocks calls fn with runs of the blocks the Volume keeps as records, as
// scanRuns reads them. A key that encodes no ref is skipped. A Volume whose
// blocks a BlockDomain serves lists none.
func (s collectorStore) ScanBlocks(ctx context.Context, fn func(refs []*block.BlockRef) error) error {
	// A BlockDomain keeps its blocks outside the records.
	if _, ok := s.v.kvtxStore.(BlockDomain); ok {
		return nil
	}

	// Read and hand over each run.
	prefix := s.v.kvKey.GetBlockFullPrefix()
	return scanRuns(ctx, s.v.kvtxStore, prefix, func(key []byte) (*block.BlockRef, bool) {
		ref := &block.BlockRef{}
		return ref, ref.UnmarshalVT(key[len(prefix):]) == nil && ref.GetHash().Validate() == nil
	}, fn)
}

// ScanUnlistedBlockPage steps up to stepLimit live or deleted keys under the
// block prefix strictly after after (nil for the start) in one read snapshot,
// filtering out blocks that already carry kindChildren in the same snapshot
// and stopping once candidateLimit unlisted blocks are found. A BlockDomain
// store returns Unsupported=true so the caller never stamps kindOrphansClear.
func (s collectorStore) ScanUnlistedBlockPage(ctx context.Context, after []byte, stepLimit, candidateLimit int) (block_gc.BlockPage, error) {
	// A BlockDomain keeps its blocks outside the records.
	if _, ok := s.v.kvtxStore.(BlockDomain); ok || stepLimit <= 0 || candidateLimit <= 0 {
		return block_gc.BlockPage{Last: after, Unsupported: true}, nil
	}

	// Open one read snapshot shared between the raw block scan and the
	// kindChildren batch filter, exposing tombstones so dense deleted runs stay
	// bounded by stepLimit.
	tx, err := s.v.kvtxStore.NewTransaction(ctx, false)
	if err != nil {
		return block_gc.BlockPage{Last: after}, err
	}
	defer tx.Discard()
	prefix := s.v.kvKey.GetBlockFullPrefix()
	it := tx.Iterate(ctx, prefix, true, false)
	defer it.Close()
	kvtx.ShowDeleted(it)
	if err := seekPastKey(it, after); err != nil {
		return block_gc.BlockPage{Last: after}, err
	}

	// Prepare the batch buffers and flush helper that filters live block refs
	// against kindChildren inside this snapshot.
	const filterBatch = 256
	page := block_gc.BlockPage{Last: after}
	lastRaw := after
	batchRefs := make([]*block.BlockRef, 0, filterBatch)
	batchKeys := make([][]byte, 0, filterBatch)
	listKeys := make([][]byte, 0, filterBatch)
	flush := func(moreAfter bool) (bool, error) {
		// Check kindChildren for the accumulated refs in one batch.
		if len(batchRefs) == 0 {
			page.Last = lastRaw
			return false, nil
		}
		listed, err := kvtx.ExistsBatch(ctx, tx, listKeys)
		if err != nil {
			return false, err
		}

		// Keep only unlisted refs and stop as soon as candidateLimit is met.
		for i, ref := range batchRefs {
			page.Last = batchKeys[i]
			if !listed[i] {
				page.Refs = append(page.Refs, ref)
				if len(page.Refs) >= candidateLimit {
					page.Full = moreAfter || i+1 < len(batchRefs)
					return true, nil
				}
			}
		}
		page.Last = lastRaw
		batchRefs, batchKeys, listKeys = batchRefs[:0], batchKeys[:0], listKeys[:0]
		return false, nil
	}

	// Step through live and deleted keys up to stepLimit, flushing every
	// filterBatch live refs so clean Volumes pay zero writes.
	for steps := 0; it.Valid(); {
		if steps >= stepLimit {
			page.Full = true
			break
		}
		steps++
		key := bytes.Clone(it.Key())
		del := kvtx.Deleted(it)
		it.Next()
		lastRaw = key
		if del {
			continue
		}
		ref := &block.BlockRef{}
		if ref.UnmarshalVT(key[len(prefix):]) != nil || ref.GetHash().Validate() != nil {
			page.Skipped = true
			continue
		}
		batchRefs = append(batchRefs, ref)
		batchKeys = append(batchKeys, key)
		listKeys = append(listKeys, append(append(bytes.Clone(livenessPrefix), block_gc.ChildrenRecordKind), block_gc.BlockKey(ref)...))
		if len(batchRefs) == filterBatch {
			reached, err := flush(it.Valid())
			if err != nil {
				return block_gc.BlockPage{Last: after}, err
			}
			if reached {
				return page, it.Err()
			}
		}
	}
	if err := it.Err(); err != nil {
		return block_gc.BlockPage{Last: after}, err
	}
	if _, err := flush(page.Full); err != nil {
		return block_gc.BlockPage{Last: after}, err
	}
	return page, nil
}

// Adopt counts the holders of every block of an unadopted Volume, such as one
// that predates its logs, and marks it adopted, as block_gc.Adopt describes,
// reporting the mark phase while it runs. It runs one adoption of this Volume
// at a time, and a caller that finds one running waits for it until ctx ends.
// An adoption from another process on the same store supersedes that adoption,
// as block_gc.Adopt describes. Adopt a Volume only once every writer that uses
// it holds what it needs under named roots.
func (v *Volume) Adopt(ctx context.Context) (block_gc.AdoptResult, error) {
	// Require liveness, then adopt one run at a time.
	if !v.HoldsRoots() {
		return block_gc.AdoptResult{}, block.ErrAtomicCommitUnsupported
	}
	unlock, err := v.adoptMu.Lock(ctx)
	if err != nil {
		return block_gc.AdoptResult{}, err
	}
	defer unlock()
	defer v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_MARK)()
	return block_gc.Adopt(block.WithBackground(ctx), collectorStore{v: v}, v.now)
}

// runBackgroundAdopt adopts the Volume, in Adopt's bounded background slices,
// each time wakeAdopt asks, until ctx ends. A failed pass, such as one that
// finds a named block stored without a child list, waits for the next request.
// An adoption another process runs supersedes a pass and finishes the work.
func (v *Volume) runBackgroundAdopt(ctx context.Context) {
	defer close(v.adoptDone)
	for {
		// Wait for a request.
		select {
		case <-ctx.Done():
			return
		case <-v.adoptWake:
		}

		// Adopt and log the outcome, pacing slices to bound background CPU.
		res, err := v.Adopt(withBackgroundAdopt(ctx))
		switch {
		case v.le == nil || ctx.Err() != nil:
		case errors.Is(err, block_gc.ErrAdoptSuperseded):
			v.le.WithError(err).Info("background adoption of the volume left to another run")
		case err != nil:
			v.le.WithError(err).Warn("background adoption of the volume failed")
		case !res.Already:
			v.le.WithField("blocks", res.Blocks).WithField("queued", res.Queued).Info("adopted the volume")
		}
	}
}

// wakeAdopt asks the background adoption for a pass, keeping at most one
// request pending. A Volume without background adoption ignores the request.
func (v *Volume) wakeAdopt() {
	select {
	case v.adoptWake <- struct{}{}:
	default:
	}
}

// Audit walks from the Volume's named roots in one snapshot and compares the
// walk with the counts and the free queue, as block_gc.Audit describes,
// reporting the mark phase while it runs. It frees nothing, and a read-only
// Volume's audit records no holes.
func (v *Volume) Audit(ctx context.Context) (block_gc.AuditResult, error) {
	if !v.HoldsRoots() {
		return block_gc.AuditResult{}, block.ErrAtomicCommitUnsupported
	}
	defer v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_MARK)()
	return block_gc.Audit(block.WithBackground(ctx), collectorStore{v: v}, v.now(), !v.readOnly)
}

// WriteOffHoles writes off the recorded hole of each block in refs, so it no
// longer holds the settle's flip, as block_gc.WriteOffHoles describes with
// what the write-off gives up. It writes nothing when a ref has no hole
// record or when the settle front or a marked list names it. An operator's
// stopped-volume command calls it.
func (v *Volume) WriteOffHoles(ctx context.Context, refs []*block.BlockRef) (block_gc.WriteOffResult, error) {
	if !v.HoldsRoots() {
		return block_gc.WriteOffResult{}, block.ErrAtomicCommitUnsupported
	}
	return block_gc.WriteOffHoles(block.WithBackground(ctx), collectorStore{v: v}, refs)
}

// HeldDowngrade converts a stopped format 13 Volume back to format 12 by
// stripping format 13 records, converting recovered/pending holes to plain
// holes, rewriting held-marked lists to plain marks, and stamping format 12
// last.
func (v *Volume) HeldDowngrade(ctx context.Context) (block_gc.HeldDowngradeResult, error) {
	// Require an atomic store and rewrite format 13 records to format 12.
	if !v.HoldsRoots() {
		return block_gc.HeldDowngradeResult{}, block.ErrAtomicCommitUnsupported
	}
	ctx = block.WithBackground(ctx)
	res, err := block_gc.HeldDowngrade(ctx, collectorStore{v: v}, nil)
	if err != nil {
		return res, err
	}

	// Stamp format 12 last so a crash mid-downgrade can resume cleanly.
	if err := v.withDirectAtomic(ctx, func(p *physicalTx) error {
		vtx, err := p.store.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		return vtx.Set(ctx, v.kvKey.GetFormatVersionKey(), store_kvkey.MarshalFormatVersion(store_kvkey.FormatVersion))
	}); err != nil {
		return res, err
	}
	v.formatVersion = store_kvkey.FormatVersion
	return res, nil
}

// ScanHoles calls fn with the block of each recorded hole and whether an
// operator wrote it off, as block_gc.ScanHoles describes. It writes nothing.
func (v *Volume) ScanHoles(ctx context.Context, fn func(ref *block.BlockRef, writtenOff bool) error) error {
	if !v.HoldsRoots() {
		return block.ErrAtomicCommitUnsupported
	}
	return block_gc.ScanHoles(block.WithBackground(ctx), collectorStore{v: v}, fn)
}

// SettleStatus reads what the settle's flip checks find, counting the front
// and the recorded holes up to limit each, as block_gc.SettleStatus
// describes. It writes nothing.
func (v *Volume) SettleStatus(ctx context.Context, limit int) (block_gc.SettleStatus, error) {
	if !v.HoldsRoots() {
		return block_gc.SettleStatus{}, block.ErrAtomicCommitUnsupported
	}
	return v.collector.SettleStatus(block.WithBackground(ctx), limit)
}

// AuditWalk runs the streaming audit of the Volume, as block_gc.Walk
// describes, keeping its records in scratch, a store of the walk's own and
// never the Volume's. It reads the Volume only in short views, so it runs
// beside writers and collection passes, and writes nothing to it. A nil
// opts.Now uses the Volume's clock.
func (v *Volume) AuditWalk(ctx context.Context, scratch kvtx.Store, opts block_gc.WalkOptions) (*block_gc.WalkResult, error) {
	if !v.HoldsRoots() {
		return nil, block.ErrAtomicCommitUnsupported
	}
	if opts.Now == nil {
		opts.Now = v.now
	}
	defer v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_MARK)()
	return block_gc.Walk(block.WithBackground(ctx), collectorStore{v: v}, scratch, opts)
}

// collectorPhase reports a collection step in the Volume's health.
func (v *Volume) collectorPhase(p block_gc.Phase) func() {
	switch p {
	case block_gc.PhaseNet:
		return v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_NET)
	case block_gc.PhaseSweep:
		return v.enterGCPhase(volume.VolumeGCPhase_VOLUME_GC_PHASE_SWEEP)
	}
	return func() {}
}

// InspectHolders streams the structure of refs and their parent lists from a read-only snapshot.
// It retains at most eight parents per ref for each following level.
func (v *Volume) InspectHolders(
	ctx context.Context, refs []*block.BlockRef, up int,
	visit func(int, *block.BlockRef, block_gc.HolderRow) error,
) ([]block_gc.HolderLevel, error) {
	// Require liveness before opening the diagnostic snapshot.
	if !v.HoldsRoots() {
		return nil, block.ErrAtomicCommitUnsupported
	}
	return v.collector.InspectHolders(ctx, refs, up, visit)
}

// _ is a type assertion
var (
	_ block_gc.AdoptStore       = collectorStore{}
	_ block_gc.BlockPageScanner = collectorStore{}
	_ volume.Collector          = (*Volume)(nil)
)
