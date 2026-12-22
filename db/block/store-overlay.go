package block

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// StoreOverlay layers an upper block store over a lower store.
//
// ctx is used for writeback requests.
type StoreOverlay struct {
	// ctx owns writeback request lifetimes.
	ctx context.Context
	// le is the logger.
	le *logrus.Entry
	// lower is the backing store, and upper is the cache/front store.
	lower, upper StoreOps
	// mode selects the read and writeback routing.
	mode OverlayMode
	// writebackTimeout bounds each writeback, zero means no timeout.
	writebackTimeout time.Duration
	// writebackPutOpts carries options for writeback puts.
	writebackPutOpts *PutOpts
	// settled reports whether the backing store holds every block written
	// to the held store, as NewWriteCacheOverlay describes. Nil never
	// attests.
	//
	// It is read before the Land, so it only spares a refused move the
	// backing store's existence read while uploads are pending. The held
	// store decides inside the Land's transaction (kvtx.AttestGate).
	settled func(context.Context) (bool, error)
}

// NewOverlay constructs a new overlay store.
//
// ctx is used for writeback requests.
func NewOverlay(
	ctx context.Context,
	le *logrus.Entry,
	lower,
	upper StoreOps,
	mode OverlayMode,
	writebackTimeout time.Duration,
	writebackPutOpts *PutOpts,
) *StoreOverlay {
	return &StoreOverlay{
		ctx:   ctx,
		le:    le,
		lower: lower,
		upper: upper,
		mode:  mode,

		writebackTimeout: writebackTimeout,
		writebackPutOpts: writebackPutOpts,
	}
}

// GetStoreParts returns the lower and upper stores.
func (o *StoreOverlay) GetStoreParts() []StorePart {
	return []StorePart{{Label: "lower", Store: o.lower}, {Label: "upper", Store: o.upper}}
}

// GetHashType returns the preferred hash type for the store.
// GetHashType should return as fast as possible (called frequently).
// If 0 is returned, the caller uses a default hash type defined by Hydra.
func (o *StoreOverlay) GetHashType() hash.HashType {
	if v := o.upper.GetHashType(); v != 0 {
		return v
	}
	return o.lower.GetHashType()
}

// GetSupportedFeatures returns the native feature bitmask for the overlay.
func (o *StoreOverlay) GetSupportedFeatures() StoreFeature {
	upper := o.upper.GetSupportedFeatures()
	lower := o.lower.GetSupportedFeatures()
	both := upper & lower
	switch o.mode {
	default:
		fallthrough
	case OverlayMode_UPPER_ONLY:
		return upper
	case OverlayMode_LOWER_ONLY:
		return lower
	case OverlayMode_UPPER_CACHE, OverlayMode_LOWER_CACHE:
		return both
	case OverlayMode_UPPER_READ_CACHE:
		return (lower & StoreFeatureNativeBatchPut) |
			(both & StoreFeatureNativeBatchExists)
	case OverlayMode_LOWER_READ_CACHE:
		return (upper & StoreFeatureNativeBatchPut) |
			(both & StoreFeatureNativeBatchExists)
	case OverlayMode_UPPER_WRITE_CACHE, OverlayMode_UPPER_READBACK_CACHE:
		return (upper & StoreFeatureNativeBatchPut) |
			(both & StoreFeatureNativeBatchExists)
	case OverlayMode_LOWER_WRITE_CACHE:
		return (lower & StoreFeatureNativeBatchPut) |
			(both & StoreFeatureNativeBatchExists)
	}
}

// BeginReadOperation opens read scopes for the overlay stores.
func (o *StoreOverlay) BeginReadOperation(ctx context.Context) (StoreOps, func(), error) {
	// Open the lower store's read scope.
	lower, lowerRelease, err := o.lower.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Open the upper store's scope and release the lower scope on failure.
	upper, upperRelease, err := o.upper.BeginReadOperation(ctx)
	if err != nil {
		lowerRelease()
		return nil, nil, err
	}

	// Return an overlay that borrows both scopes until its release callback runs.
	scoped := *o
	scoped.lower = lower
	scoped.upper = upper
	return &scoped, func() {
		upperRelease()
		lowerRelease()
	}, nil
}

// readRoute returns the stores a read tries in order and the store a hit in
// the second store fills. second is nil when reads use one store, and fill is
// nil when reads do not fill.
func (o *StoreOverlay) readRoute() (first, second, fill StoreOps) {
	switch o.mode {
	default:
		fallthrough
	case OverlayMode_UPPER_ONLY:
		return o.upper, nil, nil
	case OverlayMode_LOWER_ONLY:
		return o.lower, nil, nil
	case OverlayMode_UPPER_CACHE, OverlayMode_UPPER_READBACK_CACHE:
		return o.upper, o.lower, o.upper
	case OverlayMode_LOWER_CACHE:
		return o.lower, o.upper, o.lower
	case OverlayMode_UPPER_READ_CACHE, OverlayMode_UPPER_WRITE_CACHE:
		return o.upper, o.lower, nil
	case OverlayMode_LOWER_READ_CACHE, OverlayMode_LOWER_WRITE_CACHE:
		return o.lower, o.upper, nil
	}
}

// GetBlock gets a block with the given reference.
// The ref should not be modified or retained by GetBlock.
// Returns data, found, error.
// Returns nil, false, nil if not found.
// Note: the block may not be in the specified bucket.
func (o *StoreOverlay) GetBlock(ctx context.Context, ref *BlockRef) ([]byte, bool, error) {
	// Read the block from the overlay's first store.
	first, second, fill := o.readRoute()
	data, found, err := first.GetBlock(ctx, ref)
	if err != nil || found || second == nil {
		return data, found, err
	}

	// Read directly from the second store when the overlay does not fill a cache.
	if fill == nil {
		return second.GetBlock(ctx, ref)
	}

	// Read the second store and carry its reference edges into the cache fill.
	stored, err := o.readFill(ctx, second, fill, ref)
	if err != nil || stored == nil {
		return nil, false, err
	}
	return stored.Data, true, nil
}

// GetStoredBlock gets a block and its references using the read policy of
// GetBlock. Fills carry the references read from the answering store.
func (o *StoreOverlay) GetStoredBlock(ctx context.Context, ref *BlockRef) (*StoredBlock, error) {
	first, second, fill := o.readRoute()
	stored, err := first.GetStoredBlock(ctx, ref)
	if err != nil || stored != nil || second == nil {
		return stored, err
	}
	return o.readFill(ctx, second, fill, ref)
}

// readFill reads a block from the second store and fills it into fill when
// set. A fill carries the block's edges. Without them the block would look
// like a leaf, so a block with unknown refs is served without filling.
func (o *StoreOverlay) readFill(ctx context.Context, second, fill StoreOps, ref *BlockRef) (*StoredBlock, error) {
	stored, err := second.GetStoredBlock(ctx, ref)
	if err != nil || stored == nil {
		return nil, err
	}
	if fill != nil && stored.RefsSource.Recorded() {
		o.fill(fill, ref, stored)
	}
	return stored, nil
}

// fill writes a block read from the second store back to the first store in
// the background, bounded by the overlay context and writeback timeout.
func (o *StoreOverlay) fill(target StoreOps, ref *BlockRef, stored *StoredBlock) {
	// Skip cache writeback after the overlay lifetime ends.
	if o.ctx.Err() != nil {
		return
	}

	// Bound the cache writeback by the overlay lifetime and configured deadline.
	var ctx context.Context
	var cancel context.CancelFunc
	if o.writebackTimeout > 0 {
		ctx, cancel = context.WithTimeout(o.ctx, o.writebackTimeout)
	} else {
		ctx, cancel = context.WithCancel(o.ctx)
	}

	// Preserve the stored block's identity and outgoing edges during writeback.
	putOpts := o.writebackPutOpts.CloneVT()
	if putOpts == nil {
		putOpts = &PutOpts{}
	}
	putOpts.ForceBlockRef = ref.Clone()
	putOpts.Refs = CloneBlockRefs(stored.Refs)
	putOpts.HeldRefs = CloneBlockRefs(stored.HeldRefs)
	putOpts.RefsKnown = stored.RefsSource.Asserted()

	// Give the background writeback its own payload and cancellation cleanup.
	// The caller receives stored.Data and may modify it during the writeback.
	data := bytes.Clone(stored.Data)
	go func() {
		defer cancel()
		if _, _, err := target.PutBlock(ctx, data, putOpts); err != nil {
			o.le.WithError(err).Debug("block overlay writeback failed")
		}
	}()
}

// GetBlockExists checks if a block exists with a cid reference.
// The ref should not be modified or retained by GetBlock.
// Note: the block may not be in the specified bucket.
func (o *StoreOverlay) GetBlockExists(ctx context.Context, ref *BlockRef) (bool, error) {
	first, second, _ := o.readRoute()
	found, err := first.GetBlockExists(ctx, ref)
	if err != nil || found || second == nil {
		return found, err
	}
	return second.GetBlockExists(ctx, ref)
}

// StatBlock returns metadata about a block without reading its data.
// Returns nil, nil if the block does not exist.
func (o *StoreOverlay) StatBlock(ctx context.Context, ref *BlockRef) (*BlockStat, error) {
	first, second, _ := o.readRoute()
	stat, err := first.StatBlock(ctx, ref)
	if err != nil || stat != nil || second == nil {
		return stat, err
	}
	return second.StatBlock(ctx, ref)
}

// PutBlock puts a block into the store.
// The ref should not be modified after return.
// The second return value can optionally indicate if the block already existed.
// If the hash type is unset, use the type from GetHashType().
func (o *StoreOverlay) PutBlock(ctx context.Context, data []byte, opts *PutOpts) (*BlockRef, bool, error) {
	putOpts, syncRequested := PutOptsWithoutSync(opts)
	finish := func(ref *BlockRef, existed bool, err error) (*BlockRef, bool, error) {
		if err != nil || !syncRequested {
			return ref, existed, err
		}
		if _, syncErr := o.Sync(ctx); syncErr != nil {
			return ref, existed, syncErr
		}
		return ref, existed, nil
	}

	cacheMode := func(s1, s2 StoreOps) (*BlockRef, bool, error) {
		// Write the first store to establish the block reference.
		ref, existed, err := s1.PutBlock(ctx, data, putOpts)
		if err != nil {
			return nil, false, err
		}

		// Write the second store with the same reference and combine existence results.
		lowerOpts := putOpts.CloneVT()
		if lowerOpts == nil {
			lowerOpts = &PutOpts{}
		}
		lowerOpts.ForceBlockRef = ref
		_, lowerExisted, err := s2.PutBlock(ctx, data, lowerOpts)
		if err != nil {
			return nil, false, err
		}
		return ref, existed && lowerExisted, nil
	}

	switch o.mode {
	default:
		fallthrough
	case OverlayMode_UPPER_ONLY:
		// writes go to the upper store only.
		return finish(o.upper.PutBlock(ctx, data, putOpts))
	case OverlayMode_LOWER_ONLY:
		// writes go to the lower store only.
		return finish(o.lower.PutBlock(ctx, data, putOpts))
	case OverlayMode_UPPER_CACHE:
		// writes go to both stores.
		return finish(cacheMode(o.lower, o.upper))
	case OverlayMode_LOWER_CACHE:
		// writes go to both stores.
		return finish(cacheMode(o.upper, o.lower))
	case OverlayMode_UPPER_READ_CACHE:
		// writes go to the lower store only.
		return finish(o.lower.PutBlock(ctx, data, putOpts))
	case OverlayMode_LOWER_READ_CACHE:
		// writes go to the upper store only.
		return finish(o.upper.PutBlock(ctx, data, putOpts))
	case OverlayMode_UPPER_WRITE_CACHE:
		// writes go to the upper store only.
		return finish(o.upper.PutBlock(ctx, data, putOpts))
	case OverlayMode_LOWER_WRITE_CACHE:
		// writes go to the lower store only.
		return finish(o.lower.PutBlock(ctx, data, putOpts))
	case OverlayMode_UPPER_READBACK_CACHE:
		// writes go to the upper store only (lower is read-only).
		return finish(o.upper.PutBlock(ctx, data, putOpts))
	}
}

// PutBlockBatch writes a batch of blocks using the same target-store policy as
// PutBlock. A block written to both stores is reported as existing only when
// both stores held it.
func (o *StoreOverlay) PutBlockBatch(ctx context.Context, entries []*PutBatchEntry) ([]bool, error) {
	cacheMode := func(s1, s2 StoreOps) ([]bool, error) {
		// Write the batch to the first store.
		existed, err := s1.PutBlockBatch(ctx, entries)
		if err != nil {
			return nil, err
		}

		// Write it to the second store.
		secondExisted, err := s2.PutBlockBatch(ctx, entries)
		if err != nil {
			return nil, err
		}

		// Report a block as existing only when both stores held it.
		for i := range existed {
			existed[i] = existed[i] && secondExisted[i]
		}
		return existed, nil
	}

	switch o.mode {
	default:
		fallthrough
	case OverlayMode_UPPER_ONLY:
		return o.upper.PutBlockBatch(ctx, entries)
	case OverlayMode_LOWER_ONLY:
		return o.lower.PutBlockBatch(ctx, entries)
	case OverlayMode_UPPER_CACHE:
		return cacheMode(o.lower, o.upper)
	case OverlayMode_LOWER_CACHE:
		return cacheMode(o.upper, o.lower)
	case OverlayMode_UPPER_READ_CACHE:
		return o.lower.PutBlockBatch(ctx, entries)
	case OverlayMode_LOWER_READ_CACHE:
		return o.upper.PutBlockBatch(ctx, entries)
	case OverlayMode_UPPER_WRITE_CACHE:
		return o.upper.PutBlockBatch(ctx, entries)
	case OverlayMode_LOWER_WRITE_CACHE:
		return o.lower.PutBlockBatch(ctx, entries)
	case OverlayMode_UPPER_READBACK_CACHE:
		return o.upper.PutBlockBatch(ctx, entries)
	}
}

// GetBlockExistsBatch checks block existence using the same read policy as GetBlockExists.
func (o *StoreOverlay) GetBlockExistsBatch(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	// Query the overlay's first store before consulting its fallback.
	first, second, _ := o.readRoute()
	out, err := first.GetBlockExistsBatch(ctx, refs)
	if err != nil || second == nil {
		return out, err
	}

	// Ask the second store only for the refs the first store lacks.
	var missing []*BlockRef
	var missingIdx []int
	for i, found := range out {
		if found {
			continue
		}
		missing = append(missing, refs[i])
		missingIdx = append(missingIdx, i)
	}
	if len(missing) == 0 {
		return out, nil
	}

	// Resolve the missing references through the second store.
	secondOut, err := second.GetBlockExistsBatch(ctx, missing)
	if err != nil {
		return nil, err
	}

	// Merge the second store's answers into the original reference order.
	for i, found := range secondOut {
		out[missingIdx[i]] = found
	}
	return out, nil
}

// RmBlock deletes a block from the bucket.
// Does not return an error if the block was not present.
// In some cases, will return before confirming delete.
func (o *StoreOverlay) RmBlock(ctx context.Context, ref *BlockRef) error {
	cacheMode := func(primary, secondary StoreOps) error {
		uerr := primary.RmBlock(ctx, ref)
		lerr := secondary.RmBlock(ctx, ref)
		if uerr != nil {
			return uerr
		}
		return lerr
	}

	switch o.mode {
	default:
		fallthrough
	case OverlayMode_UPPER_ONLY:
		// removes go to the upper store only.
		return o.upper.RmBlock(ctx, ref)
	case OverlayMode_LOWER_ONLY:
		// removes go to the lower store only.
		return o.lower.RmBlock(ctx, ref)
	case OverlayMode_UPPER_CACHE:
		// removes go to both stores.
		return cacheMode(o.upper, o.lower)
	case OverlayMode_LOWER_CACHE:
		// removes go to both stores.
		return cacheMode(o.lower, o.upper)
	case OverlayMode_UPPER_READ_CACHE:
		// removes go to both stores.
		return cacheMode(o.lower, o.upper)
	case OverlayMode_LOWER_READ_CACHE:
		// removes go to both stores.
		return cacheMode(o.upper, o.lower)
	case OverlayMode_UPPER_WRITE_CACHE:
		// removes go to the upper (write) store only.
		return o.upper.RmBlock(ctx, ref)
	case OverlayMode_LOWER_WRITE_CACHE:
		// removes go to the lower (write) store only.
		return o.lower.RmBlock(ctx, ref)
	case OverlayMode_UPPER_READBACK_CACHE:
		// removes go to the upper store only. The lower store's lifecycle is
		// external.
		return o.upper.RmBlock(ctx, ref)
	}
}

// writeStore returns the field of the one store the mode writes to, or nil
// for a cache mode that writes to both.
func (o *StoreOverlay) writeStore() *StoreOps {
	switch o.mode {
	case OverlayMode_UPPER_CACHE, OverlayMode_LOWER_CACHE:
		return nil
	case OverlayMode_LOWER_ONLY, OverlayMode_UPPER_READ_CACHE, OverlayMode_LOWER_WRITE_CACHE:
		return &o.lower
	default:
		return &o.upper
	}
}

// held returns the store that holds the overlay's roots: the one store the
// mode writes to, when that store holds roots. It returns nil otherwise, and
// the overlay then holds none.
func (o *StoreOverlay) held() StoreOps {
	if w := o.writeStore(); w != nil && HoldsRoots(*w) {
		return *w
	}
	return nil
}

// HoldsRoots reports whether the store the mode writes to holds roots. Its
// roots, pins and stages are the overlay's: a block written through the
// overlay lands there, so only there can a root hold it.
func (o *StoreOverlay) HoldsRoots() bool { return o.held() != nil }

// GetRoot reads the root from the held store, or reports none.
func (o *StoreOverlay) GetRoot(ctx context.Context, name string) (*BlockRef, error) {
	if h := o.held(); h != nil {
		return h.GetRoot(ctx, name)
	}
	return nil, nil
}

// ListRoots lists the roots of the held store, or none.
func (o *StoreOverlay) ListRoots(ctx context.Context, prefix string, fn func(NamedRoot) error) error {
	if h := o.held(); h != nil {
		return h.ListRoots(ctx, prefix, fn)
	}
	return nil
}

// AttestedRootsOn reports the switch for attested roots: StoreOverlay.SetRoots
// attests only when the environment variable SPACEWAVE_ATTESTED_ROOTS is on.
// Off, the default, a move onto a block the held store lacks fails with
// ErrNotFound, and a Volume releases the attested roots it stored when it
// opens. It is read on each use, so changing it takes a restart.
func AttestedRootsOn() bool { return os.Getenv("SPACEWAVE_ATTESTED_ROOTS") == "on" }

// NewWriteCacheOverlay constructs an UPPER_WRITE_CACHE overlay of a local
// upper store over a remote lower one, with the attest gate settled, which
// SetRoots calls before it attests: it reports whether the lower store holds
// every block the upper store was written, such as an upload queue with
// nothing pending. A nil settled never attests. The upper store's own gate,
// read in the transaction that lands the root, decides: a root lands attested
// only through an upper store whose writes carry a kvtx.AttestGate that
// reports the uploads settled.
func NewWriteCacheOverlay(ctx context.Context, le *logrus.Entry, lower, upper StoreOps, settled func(context.Context) (bool, error)) *StoreOverlay {
	o := NewOverlay(ctx, le, lower, upper, OverlayMode_UPPER_WRITE_CACHE, 0, nil)
	o.settled = settled
	return o
}

// SetRoots moves the roots on the held store. With none it stores the entries
// and refuses a root that would hold a block.
//
// When the held store refuses a root onto a block it lacks with ErrNotFound,
// attested roots are on and the attest gate reports every written block in
// the backing store, SetRoots asks the backing store for each root's block,
// marks the roots it holds attested, as NamedRoot.Attested describes, and
// tries once more. A root on a block the backing store lacks stays unmarked,
// so the held store refuses it again.
//
// Invariant: a root is attested only when the backing store holds its block,
// and holds every block the held store was written before the Land. The held
// store's collector then frees only copies that stay readable through the
// backing store: a block the backing store holds was either written to the
// held store and uploaded, or read from the backing store. The held store
// reads its gate inside the Land's transaction, before the Land writes, so a
// write that commits between this call's gate read and the Land closes the
// gate the Land reads and the root is refused.
//
// Cost: nothing more for a move that lands. A refused move pays the gate, for
// the cloud store a queue summary read and one index seek, and while blocks
// are queued a local check of at most 64 of them against the catalog, then
// one backing existence batch, a round trip, and a second attempt, whose Land
// reads the gate once more in its transaction.
func (o *StoreOverlay) SetRoots(ctx context.Context, entries []*PutBatchEntry, roots []NamedRoot) error {
	// Move the roots on the held store.
	h := o.held()
	if h == nil {
		return SetRootsUnheld(ctx, o, entries, roots)
	}
	err := h.SetRoots(ctx, entries, roots)
	if !errors.Is(err, ErrNotFound) || !AttestedRootsOn() || o.settled == nil {
		return err
	}

	// Refuse to attest while a written block may be missing from the
	// backing store.
	settled, serr := o.settled(ctx)
	if serr != nil {
		return errors.Join(err, serr)
	}
	if !settled {
		return err
	}

	// Attest the roots on blocks the backing store holds, and try again.
	attested, ok, aerr := o.attest(ctx, entries, roots)
	if aerr != nil {
		return aerr
	}
	if !ok {
		return err
	}
	return h.SetRoots(ctx, entries, attested)
}

// attest returns a copy of roots with each root the held store may lack marked
// attested when the backing store holds its block, and whether it marked any.
// A root that releases its name, requires its blocks held, or holds a block
// entries store is never marked.
func (o *StoreOverlay) attest(ctx context.Context, entries []*PutBatchEntry, roots []NamedRoot) ([]NamedRoot, bool, error) {
	// Gather the roots onto a block the call does not store.
	stored := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		stored[entry.Ref.MarshalString()] = struct{}{}
	}
	var at []int
	var refs []*BlockRef
	for i, root := range roots {
		if root.Ref.GetEmpty() || root.RequireHeld {
			continue
		}
		if _, ok := stored[root.Ref.MarshalString()]; ok {
			continue
		}
		at = append(at, i)
		refs = append(refs, root.Ref)
	}
	if len(refs) == 0 {
		return nil, false, nil
	}

	// Mark those whose block the backing store holds.
	b := o.backing()
	if b == nil {
		return nil, false, nil
	}
	found, err := b.GetBlockExistsBatch(ctx, refs)
	if err != nil {
		return nil, false, err
	}
	out := slices.Clone(roots)
	var marked bool
	for j, ok := range found {
		if ok {
			out[at[j]].attested = true
			marked = true
		}
	}
	return out, marked, nil
}

// backing returns the store below the held one: the store the overlay reads
// through when the held store lacks a block. It returns nil when the mode
// reads one store, since no block there is readable through the overlay.
func (o *StoreOverlay) backing() StoreOps {
	// A mode that reads one store has nothing behind the held one.
	if _, second, _ := o.readRoute(); second == nil {
		return nil
	}

	// The backing store is the one the mode reads but does not write.
	if o.writeStore() == &o.upper {
		return o.lower
	}
	return o.upper
}

// PinRoot pins a root on the held store.
//
// Invariant: a root the held store lacks is accepted unpinned only when the
// backing store holds it. The held store's collector frees only the held
// store's copies, which stay readable through the backing store.
//
// Contract: a root reaches the backing-store fallback only as a published
// head, such as another session's state read from the remote, and its writer
// publishes a head only after every block the head reaches is in the backing
// store's catalog. The caller keeps this contract. The backing store holding
// the root does not imply that it holds the tree: an upload orders a root
// before its children and catalogs each pack as it lands, so a root can be
// cataloged while a child is still queued in the writer's cache. Accept a root
// here only from a publication, never from the catalog alone.
//
// It reads no attest gate. Accepting a root unpinned releases no hold, so it
// leaves every block of the held store held exactly as a refusal would.
// SetRoots needs the gate because an attested move drops the holds of the
// root it leaves. Waiting on the gate would stop a reader of another
// session's root for as long as this one's uploads stay pending.
func (o *StoreOverlay) PinRoot(ctx context.Context, ref *BlockRef) (func(), error) {
	// Pin on the held store, which refuses a root it lacks.
	h := o.held()
	if h == nil {
		return func() {}, nil
	}
	release, err := PinRoot(ctx, h, ref)
	if !errors.Is(err, ErrNotFound) {
		return release, err
	}

	// Accept a root the backing store holds without a pin.
	b := o.backing()
	if b == nil {
		return nil, err
	}
	found, ferr := b.GetBlockExists(ctx, ref)
	if ferr != nil {
		return nil, ferr
	}
	if !found {
		return nil, err
	}
	return func() {}, nil
}

// OpenStage returns an overlay whose writes go to a stage opened on the held
// store, reading through the other store as the overlay does.
func (o *StoreOverlay) OpenStage(ctx context.Context) (StoreOps, func(), error) {
	// Open the stage on the held store, or write through when none holds.
	h := o.held()
	if h == nil {
		return o, func() {}, nil
	}
	staged, release, err := OpenStage(ctx, h)
	if err != nil {
		return nil, nil, err
	}

	// Swap the write store for the stage in a copy of the overlay.
	scoped := *o
	*scoped.writeStore() = staged
	return &scoped, release, nil
}

// StageRoots reads the blocks the held store's stage holds.
func (o *StoreOverlay) StageRoots(ctx context.Context) ([]*BlockRef, error) {
	if h := o.held(); h != nil {
		return StageRoots(ctx, h)
	}
	return nil, nil
}

// ReleaseRoots drops a stage's holds on the held store.
func (o *StoreOverlay) ReleaseRoots(ctx context.Context, refs []*BlockRef) error {
	if h := o.held(); h != nil {
		return ReleaseRoots(ctx, h, refs)
	}
	return nil
}

// Sync fences both overlay stores and reports fenced only when both did.
func (o *StoreOverlay) Sync(ctx context.Context) (bool, error) {
	upperFenced, err := o.upper.Sync(ctx)
	lowerFenced, lerr := o.lower.Sync(ctx)
	if err == nil {
		err = lerr
	}
	return upperFenced && lowerFenced, err
}

// MarkRootsComplete records completion proofs in the write store.
func (o *StoreOverlay) MarkRootsComplete(ctx context.Context, roots []*BlockRef) error {
	return MarkRootsComplete(ctx, o.held(), roots)
}

// RootsComplete reads completion proofs from the write store.
func (o *StoreOverlay) RootsComplete(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return RootsComplete(ctx, o.held(), refs)
}

// HeldRoots reads which blocks the write store holds.
func (o *StoreOverlay) HeldRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HeldRoots(ctx, o.held(), refs)
}

// HoldCompleteRoots holds proved roots under the write store's stage.
func (o *StoreOverlay) HoldCompleteRoots(ctx context.Context, refs []*BlockRef) ([]bool, error) {
	return HoldCompleteRoots(ctx, o.held(), refs)
}

// _ is a type assertion
var (
	_ StoreOps    = (*StoreOverlay)(nil)
	_ StoreParts  = (*StoreOverlay)(nil)
	_ LeasedRoots = (*StoreOverlay)(nil)
	_ RootProofs  = (*StoreOverlay)(nil)
)
