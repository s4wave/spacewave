package bucket_lookup

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	pkgerrors "github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/sirupsen/logrus"
)

const (
	transformConfEnvelopeMagic      = "SWTC"
	transformConfEnvelopeVersion    = byte(1)
	transformConfEnvelopeHeaderSize = len(transformConfEnvelopeMagic) + 1
)

// Cursor contains and manages state for interfacing with objects and references
// across multiple buckets and transformation configurations.
type Cursor struct {
	// bus is the controller bus.
	bus bus.Bus
	// sfs is the step factory set.
	sfs *block_transform.StepFactorySet
	// le is the logger.
	le *logrus.Entry
	// ref is the current ref and contains the current transform config ref.
	ref *bucket.ObjectRef
	// bkt is the store handle.
	bkt bucket.BucketOps
	// opArgs is the bucket ID / volume ID pair used for bkt.
	opArgs *bucket.BucketOpArgs
	// bucketIDOverride forces implicit reference traversal to stay in one mounted bucket.
	bucketIDOverride string
	// xfrm is the transformer handle.
	xfrm block.Transformer
	// transformConf is the transform conf used for xfrm.
	transformConf *block_transform.Config
	// transformConfID is the id of transformConf among the confs of the head
	// the cursor reads under, or zero for a head that never switched its conf.
	transformConfID uint32
	// earlierConfs are the earlier transform confs of that head, which xfrm
	// resolves the transform id of a block ref to.
	earlierConfs []*block_transform.EarlierConfig
	// decodedBlocks borrows decoded-block retention from the owning object lifecycle.
	decodedBlocks *block.DecodedBlockCache
	// transactionStore overrides the bucket store for block transactions.
	transactionStore block.StoreOps
	// storeWrappers rebuild transactionStore, in order, over the store of each
	// bucket the cursor enters.
	storeWrappers []StoreWrapper
	// rel is a release function.
	rel func()
}

// StoreWrapper wraps the block store of a bucket for a cursor's block
// transactions.
type StoreWrapper func(ctx context.Context, store block.StoreOps) (block.StoreOps, error)

// NewCursor constructs a new Cursor with the provided parameters.
//
// This function allows the caller to create a Cursor with specific details,
// providing more control over the Cursor's initial state compared to BuildCursor.
//
// NOTE: BuildCursor or BuildEmptyCursor is almost always recommended instead.
//
// Parameters:
// - ctx: The context for the operation
// - b: The controller bus
// - le: The logger entry
// - sfs: The step factory set
// - bkt: The bucket to use
// - xfrm: The transformer to use (can be nil)
// - ref: The initial object reference (can be nil)
// - opArgs: The bucket operation arguments
// - transformConf: The transform configuration (can be nil)
//
// Returns a new Cursor instance and any error encountered during creation.
func NewCursor(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	bkt bucket.BucketOps,
	xfrm block.Transformer,
	ref *bucket.ObjectRef,
	opArgs *bucket.BucketOpArgs,
	transformConf *block_transform.Config,
) *Cursor {
	return NewCursorWithRelease(ctx, b, le, sfs, bkt, xfrm, ref, opArgs, transformConf, nil, "")
}

// NewCursorWithRelease constructs a new Cursor with the provided parameters and
// release callback. bucketIDOverride pins implicit references to a mounted
// bucket; an empty value preserves the bucket in each reference.
func NewCursorWithRelease(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	bkt bucket.BucketOps,
	xfrm block.Transformer,
	ref *bucket.ObjectRef,
	opArgs *bucket.BucketOpArgs,
	transformConf *block_transform.Config,
	rel func(),
	bucketIDOverride string,
) *Cursor {
	// Supply empty reference and operation records when the caller omitted them.
	if ref == nil {
		ref = &bucket.ObjectRef{}
	}
	if opArgs == nil {
		opArgs = &bucket.BucketOpArgs{}
	}

	// Bind implicit reference routing before publishing the cursor. A ref
	// that names its own transform confs supplies the table xfrm serves.
	return &Cursor{
		le:               le,
		bus:              b,
		sfs:              sfs,
		bkt:              bkt,
		xfrm:             xfrm,
		ref:              ref,
		opArgs:           opArgs,
		transformConf:    transformConf,
		transformConfID:  ref.GetTransformConfId(),
		earlierConfs:     ref.GetEarlierTransformConfs(),
		rel:              rel,
		bucketIDOverride: bucketIDOverride,
	}
}

// BuildCursor constructs a new cursor with an initial object ref, configuration,
// an initial operation configuration (bucket and volume ID), and a controller
// bus to acquire handles. Constructing the cursor will also acquire a lookup
// handle. If the volume ID is set, will acquire a bucket handle for writing.
//
// The initial object ref can have an empty root block reference, as long as the
// bucket ID is specified. The object ref can be nil to create an empty cursor,
// which can be used with FollowRef to access buckets.
//
// Some cursor methods will return another cursor, cloning existing references
// if necessary. Release should be called at least once on all cursors created.
// Cursor calls are not concurrency safe.
func BuildCursor(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	volumeID string,
	ref *bucket.ObjectRef,
	transformConf *block_transform.Config,
) (*Cursor, error) {
	// Build the transformer for the cursor's initial configuration.
	var xfrm block.Transformer
	if !transformConf.GetEmpty() {
		var err error
		xfrm, err = block_transform.NewTransformer(controller.ConstructOpts{
			Logger: le,
		}, sfs, transformConf)
		if err != nil {
			return nil, err
		}
	} else {
		transformConf = nil
	}

	// Construct the cursor and require a bucket for a nonempty reference.
	c := &Cursor{
		le:            le,
		bus:           b,
		sfs:           sfs,
		opArgs:        &bucket.BucketOpArgs{VolumeId: volumeID},
		xfrm:          xfrm,
		transformConf: transformConf,
	}
	refBucketID := ref.GetBucketId()
	if !ref.GetEmpty() && refBucketID == "" {
		return nil, errors.New("reference not empty: bucket id must be specified")
	}

	// if a bucket id is specified, FollowRef to build the stores.
	if !ref.GetEmpty() || refBucketID != "" {
		return c.FollowRef(ctx, ref)
	}
	return c, nil
}

// BuildEmptyCursor constructs a bucket handle with a new blank ObjectRef.
//
// The optional transform config is used to transform block reads/writes.
// If set, the transform config is stored in-line in the root ObjectRef.
func BuildEmptyCursor(
	ctx context.Context,
	b bus.Bus,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	bucketID, volumeID string,
	transformConf *block_transform.Config,
	putOpts *block.PutOpts,
) (*Cursor, *bucket.ObjectRef, error) {
	if bucketID == "" || volumeID == "" {
		return nil, nil, errors.New("bucket id and volume id must be specified")
	}
	c, err := BuildCursor(
		ctx,
		b,
		le,
		sfs,
		volumeID,
		&bucket.ObjectRef{BucketId: bucketID, TransformConf: transformConf.CloneVT()},
		nil,
	)
	if err != nil {
		return nil, nil, err
	}
	return c, c.ref, nil
}

// MarshalTransformConf marshals a transform configuration in the
// content-addressed envelope format.
func MarshalTransformConf(transformConf *block_transform.Config) ([]byte, error) {
	// Serialize the transform configuration payload.
	data, err := transformConf.MarshalVT()
	if err != nil {
		return nil, err
	}

	// Wrap the transform configuration in its versioned envelope.
	envelope := make([]byte, transformConfEnvelopeHeaderSize+len(data))
	copy(envelope, transformConfEnvelopeMagic)
	envelope[len(transformConfEnvelopeMagic)] = transformConfEnvelopeVersion
	copy(envelope[transformConfEnvelopeHeaderSize:], data)
	return envelope, nil
}

// UnmarshalTransformConf unmarshals the content-addressed envelope format.
func UnmarshalTransformConf(data []byte) (*block_transform.Config, error) {
	// Extract the transform payload from its versioned envelope.
	if len(data) < transformConfEnvelopeHeaderSize ||
		string(data[:len(transformConfEnvelopeMagic)]) != transformConfEnvelopeMagic {
		return nil, errors.New("transform config has no envelope")
	}
	if data[len(transformConfEnvelopeMagic)] != transformConfEnvelopeVersion {
		return nil, errors.New("unsupported transform config envelope version")
	}
	payload := data[transformConfEnvelopeHeaderSize:]

	// Decode the transform configuration from the verified payload.
	conf := &block_transform.Config{}
	if err := conf.UnmarshalVT(payload); err != nil {
		return nil, err
	}
	return conf, nil
}

// WriteTransformConf writes a transformation configuration and returns the block ref.
func WriteTransformConf(
	ctx context.Context,
	bk block.StoreOps,
	xfrm block.Transformer,
	putOpts *block.PutOpts,
	transformConf *block_transform.Config,
) (*block.BlockRef, bool, error) {
	// Encode the config.
	dat, err := MarshalTransformConf(transformConf)
	if err != nil {
		return nil, false, err
	}
	if xfrm != nil {
		dat, err = xfrm.EncodeBlock(dat)
		if err != nil {
			return nil, false, err
		}
	}

	// The config references no blocks.
	opts := putOpts.CloneVT()
	if opts == nil {
		opts = &block.PutOpts{}
	}
	opts.RefsKnown = true
	return bk.PutBlock(ctx, dat, opts)
}

// FetchTransformConf fetches a transform config. It returns an error wrapping
// block.ErrNotFound when the block is not found, and never a nil config: a
// caller would read a missing config as the empty one, which describes raw
// blocks, and would then store new blocks of an encrypted object in the clear.
func FetchTransformConf(
	ctx context.Context,
	bk block.StoreOps,
	tconfRef *block.BlockRef,
	xfrm block.Transformer,
) (*block_transform.Config, error) {
	// Fetch the transform configuration block from the bucket.
	data, ok, err := bk.GetBlock(ctx, tconfRef)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, pkgerrors.Wrap(block.NotFoundError(tconfRef), "fetch transform config")
	}

	// Decode the transform configuration block with the current transformer.
	if xfrm != nil {
		data, err = xfrm.DecodeBlock(data)
		if err != nil {
			return nil, err
		}
	}
	return UnmarshalTransformConf(data)
}

// Clone clones the block cursor.
func (c *Cursor) Clone() *Cursor {
	return c.clone()
}

// CloneWithLocalOnlyReads clones the cursor and disables network lookup reads
// for lookup-backed buckets.
func (c *Cursor) CloneWithLocalOnlyReads() *Cursor {
	nc := c.clone()
	if lb, ok := nc.bkt.(*lookupBucket); ok {
		nc.bkt = &lookupBucket{h: lb.h, localOnly: true}
	}
	return nc
}

// BuildTransaction builds a block transaction at the cursor location, with
// optional putOpts.
func (c *Cursor) BuildTransaction(putOpts *block.PutOpts) (*block.Transaction, *block.Cursor) {
	return c.BuildTransactionWithStore(putOpts, nil)
}

// BuildTransactionWithStore builds a block transaction using the supplied store.
func (c *Cursor) BuildTransactionWithStore(putOpts *block.PutOpts, store block.StoreOps) (*block.Transaction, *block.Cursor) {
	if store == nil {
		store = c.transactionStore
	}
	return c.BuildTransactionAtRefWithStore(putOpts, c.ref.GetRootRef(), store)
}

// SetTransactionStore makes block transactions built from this cursor use
// store. The store belongs to the current bucket: following a ref into another
// bucket writes to that bucket's store.
func (c *Cursor) SetTransactionStore(store block.StoreOps) {
	c.transactionStore = store
	c.storeWrappers = nil
}

// WrapTransactionStore wraps the store block transactions use. Following a
// ref into another bucket applies wrap again, after earlier wrappers, to that
// bucket's store, so the wrapping holds in every bucket the cursor reaches.
func (c *Cursor) WrapTransactionStore(ctx context.Context, wrap StoreWrapper) error {
	// Wrap the current store, then remember wrap for the next bucket.
	store, err := wrap(ctx, c.GetBlockStore())
	if err != nil {
		return err
	}
	c.transactionStore = store
	c.storeWrappers = append(c.storeWrappers[:len(c.storeWrappers):len(c.storeWrappers)], wrap)
	return nil
}

// BuildTransactionAtRef builds a transaction rooted at the reference.
func (c *Cursor) BuildTransactionAtRef(putOpts *block.PutOpts, ref *block.BlockRef) (*block.Transaction, *block.Cursor) {
	return c.BuildTransactionAtRefWithStore(putOpts, ref, nil)
}

// BuildTransactionAtRefWithStore builds a transaction rooted at the reference using the supplied store.
func (c *Cursor) BuildTransactionAtRefWithStore(putOpts *block.PutOpts, ref *block.BlockRef, store block.StoreOps) (*block.Transaction, *block.Cursor) {
	// Select the transaction store and write options for the cursor.
	if store == nil {
		store = c.transactionStore
	}
	if store == nil {
		store = c.bkt
	}
	if putOpts == nil {
		putOpts = c.defaultPutOpts()
	}

	// Build the transaction with the cursor's decoded-block cache.
	tx, cursor := block.NewTransaction(store, c.xfrm, ref, putOpts)
	tx.SetDecodedBlockCache(c.decodedBlocks)
	return tx, cursor
}

func (c *Cursor) defaultPutOpts() *block.PutOpts {
	bkt, ok := c.bkt.(bucket.Bucket)
	if !ok {
		return nil
	}
	return bkt.GetBucketConfig().GetPutOpts()
}

// FollowRef attempts to follow a object reference using the bucket ID from the reference.
//
// Keeps the same volume ID from the existing cursor.
// If the reference bucket id is empty, uses the existing bucket id.
func (c *Cursor) FollowRef(
	ctx context.Context,
	objRef *bucket.ObjectRef,
) (*Cursor, error) {
	opArgs := &bucket.BucketOpArgs{
		BucketId: c.opArgs.GetBucketId(),
		VolumeId: c.opArgs.GetVolumeId(),
	}
	if c.bucketIDOverride != "" {
		opArgs.BucketId = c.bucketIDOverride
	} else if refBucketID := objRef.GetBucketId(); refBucketID != "" {
		opArgs.BucketId = refBucketID
	}
	return c.FollowRefWithOpArgs(ctx, objRef, opArgs)
}

// FollowsInPlace reports whether FollowRef(objRef) keeps this cursor's bucket,
// store and transformer. A transaction c builds at objRef's root block then
// reads what one built from the followed cursor would, without the followed
// cursor's allocations or bucket lookup.
func (c *Cursor) FollowsInPlace(objRef *bucket.ObjectRef) bool {
	// Following into another bucket acquires that bucket's handle.
	bucketID := objRef.GetBucketId()
	if c.bucketIDOverride != "" {
		bucketID = c.bucketIDOverride
	}
	if bucketID != "" && bucketID != c.opArgs.GetBucketId() {
		return false
	}

	// Following a different transform config builds another transformer, as
	// does following other earlier confs of the same config.
	if !objRef.HasTransformTable() {
		return true
	}
	if !objRef.SameTransformTable(c.transformConfID, c.earlierConfs) {
		return false
	}
	tconfRef := objRef.GetTransformConfRef()
	if tconfRef.GetEmpty() {
		return sameTransformConf(c.transformConf, objRef.GetTransformConf())
	}
	cur := c.ref.GetTransformConfRef()
	return !cur.GetEmpty() && cur.EqualsRef(tconfRef)
}

// sameTransformConf reports whether two transform confs describe the same
// stored encoding. Nil and empty confs both describe raw blocks.
func sameTransformConf(a, b *block_transform.Config) bool {
	return (a.GetEmpty() && b.GetEmpty()) || a.EqualVT(b)
}

// FollowRefWithOpArgs attempts to follow a object reference.
//
// The op args are used to control which bucket and volume ID are used.
// If no volume ID is set, uses a cross-volume read-only lookup.
// The bucket ID in the reference is ignored.
// If opArgs is nil re-uses the current op args for cursor c.
func (c *Cursor) FollowRefWithOpArgs(
	ctx context.Context,
	objRef *bucket.ObjectRef,
	opArgs *bucket.BucketOpArgs,
) (*Cursor, error) {
	return c.followRefWithOpArgs(ctx, objRef, opArgs, false, false)
}

// FollowRefWithOpArgsReadOnly attempts to follow a object reference through
// lookup-only bucket handles.
func (c *Cursor) FollowRefWithOpArgsReadOnly(
	ctx context.Context,
	objRef *bucket.ObjectRef,
	opArgs *bucket.BucketOpArgs,
	returnIfIdle bool,
) (*Cursor, error) {
	return c.followRefWithOpArgs(ctx, objRef, opArgs, true, returnIfIdle)
}

func (c *Cursor) followRefWithOpArgs(
	ctx context.Context,
	objRef *bucket.ObjectRef,
	opArgs *bucket.BucketOpArgs,
	readOnly bool,
	returnIfIdle bool,
) (*Cursor, error) {
	// Write under the head's block key where the ref's own was replaced.
	objRef, err := c.rekeyRef(objRef)
	if err != nil {
		return nil, err
	}

	// Copy the bucket arguments while retaining the current stores and transform.
	var rel func()
	bkt, xfrm := c.bkt, c.xfrm
	transformConf := c.transformConf
	transformConfID, earlierConfs := c.transformConfID, c.earlierConfs
	if opArgs == nil {
		opArgs = c.opArgs.CloneVT()
	} else {
		opArgs = opArgs.CloneVT()
	}

	// if the cursor is switching bucket IDs
	switchingBucket := opArgs.GetBucketId() != "" && c.opArgs.GetBucketId() != opArgs.GetBucketId()
	if switchingBucket {
		// acquire the new bucket handle
		if readOnly {
			var handle Handle
			var handleRel directive.Reference
			handle, _, handleRel, err = StartBucketLookupOperation(ctx, c.bus, returnIfIdle, opArgs.CloneVT())
			if err == nil && handle == nil {
				err = bucket.ErrBucketNotFound
			}
			if err == nil && returnIfIdle && handle.GetBucketConfig() == nil {
				err = bucket.ErrBucketNotFound
			}
			if err == nil {
				bkt = NewBucketFromHandle(handle)
				if handleRel != nil {
					rel = handleRel.Release
				}
			}
			if err != nil && handleRel != nil {
				handleRel.Release()
			}
		}
		if !readOnly {
			bkt, rel, err = StartBucketRWOperation(
				ctx,
				c.bus,
				opArgs.CloneVT(),
			)
		}
		if err != nil {
			return nil, err
		}
	}

	// fetch the transform config block, if set.
	// use the previous bucket ref (transformed) to fetch it
	// wrap bkRaw with the result
	applyTransformConf := func(bc *block_transform.Config) error {
		// Reuse the transformer when the configuration and the earlier
		// confs listed with it are unchanged.
		if transformConf.EqualVT(bc) && objRef.SameTransformTable(transformConfID, earlierConfs) {
			// no-op equiv to old config
			return nil
		}

		// Build the transformer for the replacement configuration, which
		// resolves marked block refs to the earlier confs the ref lists.
		blockXfrm, err := block_transform.NewTransformerSet(
			controller.ConstructOpts{Logger: c.le},
			c.sfs,
			bc,
			objRef.GetTransformConfId(),
			objRef.GetEarlierTransformConfs(),
		)
		if err != nil {
			return err
		}
		transformConf, xfrm = bc, blockXfrm
		transformConfID, earlierConfs = objRef.GetTransformConfId(), bucket.CloneEarlierTransformConfs(objRef.GetEarlierTransformConfs())

		return nil
	}

	// check if transform config changed
	oldTconfRef := c.ref.GetTransformConfRef()
	refTconfRef := objRef.GetTransformConfRef()
	refTconf := objRef.GetTransformConf()

	// A cross-bucket reference with no transform metadata is raw in its
	// destination bucket. Do not carry the source bucket's decoder across it,
	// nor the transform id a decode under an earlier conf stamped on its root.
	var rawRoot bool
	if c.opArgs.GetBucketId() != "" &&
		c.opArgs.GetBucketId() != opArgs.GetBucketId() &&
		!objRef.HasTransformTable() {
		transformConf, xfrm = nil, nil
		transformConfID, earlierConfs = 0, nil
		rawRoot = true
	}
	if !refTconf.GetEmpty() || (refTconfRef.GetEmpty() && objRef.GetTransformConfId() != 0) {
		// apply in-line transform config
		err = applyTransformConf(refTconf)
	} else if !refTconfRef.GetEmpty() {
		// referenced config: check if references are equal
		if oldTconfRef.GetEmpty() || !oldTconfRef.EqualsRef(refTconfRef) ||
			!objRef.SameTransformTable(transformConfID, earlierConfs) {
			// transform config ref changed, fetch new transform config
			// use old transformer to transform the conf
			var bc *block_transform.Config
			bc, err = FetchTransformConf(ctx, bkt, refTconfRef, xfrm)
			if err == nil {
				err = applyTransformConf(bc)
			}
		}
	}

	// handle any error from the above operation
	if err != nil {
		if rel != nil {
			rel()
		}
		return nil, err
	}

	// Rebuild the transaction store over the destination bucket, since the
	// source store belongs to the source bucket.
	ncc := c.clone()
	ncc.bkt = bkt
	if switchingBucket {
		ncc.transactionStore = nil
		for _, wrap := range c.storeWrappers {
			store, err := wrap(ctx, ncc.GetBlockStore())
			if err != nil {
				if rel != nil {
					rel()
				}
				return nil, err
			}
			ncc.transactionStore = store
		}
	}

	// Return the cursor at the destination.
	ncc.xfrm = xfrm
	ncc.ref = objRef.Clone()
	if rawRoot && ncc.ref != nil {
		ncc.ref.RootRef = block.IdentityRef(ncc.ref.RootRef)
	}
	ncc.transformConf = transformConf
	ncc.transformConfID, ncc.earlierConfs = transformConfID, earlierConfs
	ncc.rel = rel
	ncc.opArgs = opArgs

	return ncc, nil
}

// rekeyRef returns ref as FollowRef follows it: ref itself, or ref switched to
// this cursor's transform conf when that conf's block key replaced the one ref
// names inline.
//
// An object ref carries the conf its head wrote under, so an object keeps that
// conf when its head moves to the key of a newer key epoch. Every write to the
// object would then go on under a key a removed participant holds. The switched
// ref writes under the head's key and lists ref's own conf, so it reads every
// block ref reached, and the first write stores it.
//
// Only a key of an earlier conf the head lists is replaced: any other belongs to
// data of another head. Cost: none for a ref under the head's conf, and otherwise
// a comparison with the key of each earlier conf. It reads no block.
func (c *Cursor) rekeyRef(ref *bucket.ObjectRef) (*bucket.ObjectRef, error) {
	// Most refs name no conf or the head's.
	conf := ref.GetTransformConf()
	if len(c.earlierConfs) == 0 || conf.GetEmpty() || !ref.GetTransformConfRef().GetEmpty() || conf.EqualVT(c.transformConf) {
		return ref, nil
	}

	// Keep a conf whose key the head never wrote under. Compare the key alone:
	// a head that changed its compression kept its key and lists no conf for it,
	// while objects written before still name the old compression.
	held := func(ec *block_transform.EarlierConfig) bool {
		return transform_blockenc.SameBlockKey(ec.GetConf(), conf)
	}
	if !transform_blockenc.ReplacesBlockKey(conf, c.transformConf) || !slices.ContainsFunc(c.earlierConfs, held) {
		return ref, nil
	}
	return ref.SwitchTransformConf(c.transformConf)
}

// SetRootRef sets the cursor's root ref.
func (c *Cursor) SetRootRef(b *block.BlockRef) {
	if c.ref == nil {
		c.ref = &bucket.ObjectRef{}
	}
	c.ref.RootRef = b
}

// SetRootRefBucket sets the cursor's root ref bucket.
// Note: SetRootRefBucket does not actually traverse to the bucket.
func (c *Cursor) SetRootRefBucket(b string) {
	if c.ref == nil {
		c.ref = &bucket.ObjectRef{}
	}
	c.ref.BucketId = b
}

// GetBaseStore returns the bucket the cursor was built over, beneath any
// transaction store and without the transform. It may keep blocks in memory
// itself, as a Space World's PendingStore over its pages does, so build a
// transaction store or a rebound cursor over it, and prove what is stored with
// GetRawBucket instead.
func (c *Cursor) GetBaseStore() bucket.BucketOps {
	return c.bkt
}

// GetRawBucket returns the bucket that stores the cursor's blocks, beneath any
// transaction store, and beneath any store the cursor was built over that keeps
// blocks in memory (block.KeepsBlocks), such as a Space's PendingStore or a
// wrapper of it, without the transform. It reports only blocks it stores, never
// a block a store keeps in memory until a commit lands it, so prove what is
// stored against it. Read and write blocks through GetBlockStore, which sees
// the kept blocks.
func (c *Cursor) GetRawBucket() bucket.BucketOps {
	return block.StoredStore(c.bkt)
}

// GetBlockStore returns the encoded store every read and write at this cursor
// goes through: the transaction store when one is set, else the bucket. It sees
// blocks a transaction store keeps in memory, such as a stage's small writes a
// PendingStore holds until a commit lands them.
func (c *Cursor) GetBlockStore() block.StoreOps {
	if c.transactionStore != nil {
		return c.transactionStore
	}
	return c.bkt
}

// GetTransformer returns the bucket transformer.
// May return nil.
func (c *Cursor) GetTransformer() block.Transformer {
	return c.xfrm
}

// PutBlock puts a block into the store, applying any configured transforms.
// The ref should not be modified after return.
// The second return value can optionally indicate if the block already existed.
// If the hash type is unset, use the type from GetHashType().
func (c *Cursor) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	var err error
	if c.xfrm != nil {
		// Copy the data since EncodeBlock might reuse the buffer.
		dataOrig := data
		data = make([]byte, len(dataOrig))
		copy(data, dataOrig)
		data, err = c.xfrm.EncodeBlock(data)
		if err != nil {
			return nil, false, err
		}
	}
	return c.GetBlockStore().PutBlock(ctx, data, opts)
}

// PutBlockBatch writes a batch into the store, applying any configured
// transforms. A transformed entry keeps every field of its entry but the data,
// so a fill or an external block stays one.
func (c *Cursor) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if c.xfrm == nil {
		return c.GetBlockStore().PutBlockBatch(ctx, entries)
	}

	transformed := make([]*block.PutBatchEntry, len(entries))
	for i, entry := range entries {
		if entry.Tombstone {
			transformed[i] = entry
			continue
		}
		data, err := c.xfrm.EncodeBlock(bytes.Clone(entry.Data))
		if err != nil {
			return nil, err
		}
		next := *entry
		next.Data = data
		transformed[i] = &next
	}
	return c.GetBlockStore().PutBlockBatch(ctx, transformed)
}

// GetBlock gets a block with a cid reference, applying any configured transforms.
// The ref should not be modified or retained by GetBlock.
// Note: the block may not be in the specified bucket.
func (c *Cursor) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	data, found, err := c.GetBlockStore().GetBlock(ctx, ref)
	if err != nil || !found {
		return nil, found, err
	}
	if c.xfrm != nil {
		data, err = c.xfrm.DecodeBlock(data)
		if err != nil {
			return nil, true, err
		}
	}
	return data, true, nil
}

// GetBlockExistsBatch checks whether all block references exist.
func (c *Cursor) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return c.GetBlockStore().GetBlockExistsBatch(ctx, refs)
}

// GetRef returns a copy of the current object ref.
func (c *Cursor) GetRef() *bucket.ObjectRef {
	if c.ref == nil {
		return &bucket.ObjectRef{}
	}
	return c.ref.Clone()
}

// GetOpArgs returns a copy of the current operation args.
func (c *Cursor) GetOpArgs() *bucket.BucketOpArgs {
	if c.opArgs == nil {
		return &bucket.BucketOpArgs{}
	}
	return c.opArgs.CloneVT()
}

// GetBucketIDOverride returns the bucket used for implicit child references.
func (c *Cursor) GetBucketIDOverride() string {
	if c == nil {
		return ""
	}
	return c.bucketIDOverride
}

// GetRefWithOpArgs gets the ref and sets the BucketId and TransformConf (if unset).
func (c *Cursor) GetRefWithOpArgs() *bucket.ObjectRef {
	// Fill missing bucket and transform metadata in a copy of the object reference.
	ref := c.ref.Clone()
	if ref == nil {
		ref = &bucket.ObjectRef{}
	}
	if ref.BucketId == "" {
		ref.BucketId = c.opArgs.GetBucketId()
	}
	if ref.TransformConfRef.GetEmpty() {
		ref.TransformConf = c.transformConf.Clone()
		ref.TransformConfId = c.transformConfID
		ref.EarlierTransformConfs = bucket.CloneEarlierTransformConfs(c.earlierConfs)
	}
	return ref
}

// RefWithInlineTransform returns a copy of ref with the cursor's resolved
// transform inline and no transform configuration reference. Other reference
// fields, including an empty bucket ID, remain unchanged.
func (c *Cursor) RefWithInlineTransform(ref *bucket.ObjectRef) *bucket.ObjectRef {
	// Replace only the transform metadata in a copied reference.
	out := ref.Clone()
	if out == nil {
		out = &bucket.ObjectRef{}
	}
	out.TransformConf = c.transformConf.Clone()
	out.TransformConfRef = nil
	out.TransformConfId = c.transformConfID
	out.EarlierTransformConfs = bucket.CloneEarlierTransformConfs(c.earlierConfs)
	return out
}

// Rebind constructs a cursor over a replacement bucket at ref and opArgs,
// retaining the current decoder and implicit bucket override. The caller keeps
// the source cursor alive and releases the returned cursor separately.
// release, when non-nil, runs when the returned cursor is released.
func (c *Cursor) Rebind(ctx context.Context, bkt bucket.BucketOps, ref *bucket.ObjectRef, opArgs *bucket.BucketOpArgs, release func()) *Cursor {
	// Build the cursor over the replacement bucket with the current decoder.
	nc := NewCursorWithRelease(ctx, c.bus, c.le, c.sfs, bkt, c.xfrm, ref, opArgs, c.transformConf, release, c.bucketIDOverride)

	// Keep the conf table the decoder serves, which ref may not name.
	nc.transformConfID, nc.earlierConfs = c.transformConfID, c.earlierConfs
	return nc
}

// SameTransform reports whether both cursors decode the same stored encoding.
// Nil and empty configurations both describe raw blocks.
func (c *Cursor) SameTransform(other *Cursor) bool {
	// The current confs must match, and so must the earlier confs a marked
	// block ref resolves to.
	if !sameTransformConf(c.transformConf, other.transformConf) {
		return false
	}
	return (&bucket.ObjectRef{TransformConfId: c.transformConfID, EarlierTransformConfs: c.earlierConfs}).
		SameTransformTable(other.transformConfID, other.earlierConfs)
}

// TransformKey returns the serialized transform identity used to distinguish
// traversals of stored blocks under different decoders.
func (c *Cursor) TransformKey() (string, error) {
	// A head that never switched its conf is identified by the conf alone.
	if c.transformConfID == 0 && len(c.earlierConfs) == 0 {
		data, err := c.transformConf.MarshalVT()
		return string(data), err
	}

	// Otherwise the earlier confs and the current conf's id are part of it.
	data, err := (&bucket.ObjectRef{
		TransformConf:         c.transformConf,
		TransformConfId:       c.transformConfID,
		EarlierTransformConfs: c.earlierConfs,
	}).MarshalVT()
	return string(data), err
}

// copyDestinationRef preserves the source encoding in a reference into this
// cursor's bucket, explicitly resetting an inherited transform for raw data.
func (c *Cursor) copyDestinationRef(ctx context.Context, srcCursor *Cursor) (*bucket.ObjectRef, error) {
	// Preserve the source encoding in the destination reference.
	destinationRef := srcCursor.RefWithInlineTransform(srcCursor.ref)
	destinationRef.BucketId = c.opArgs.GetBucketId()

	// An empty source transform means the copied blocks are raw at rest. When
	// the destination parent is transformed, make that raw encoding explicit
	// in the returned ref so nested references reset the inherited decoder.
	if srcCursor.transformConf.GetEmpty() && !c.transformConf.GetEmpty() {
		if c.bkt == nil {
			return nil, pkgerrors.New("destination bucket is nil")
		}
		transformConfRef, _, err := WriteTransformConf(
			ctx,
			c.bkt,
			c.xfrm,
			c.defaultPutOpts(),
			&block_transform.Config{},
		)
		if err != nil {
			return nil, pkgerrors.Wrap(err, "write raw transform config")
		}
		destinationRef.TransformConf = nil
		destinationRef.TransformConfRef = transformConfRef
	}

	return destinationRef, nil
}

// SetDecodedBlockCache sets the lifecycle-owned decoded-block cache borrowed by the cursor.
func (c *Cursor) SetDecodedBlockCache(cache *block.DecodedBlockCache) {
	if c == nil {
		return
	}
	c.decodedBlocks = cache
}

// GetDecodedBlockCache returns the decoded-block cache the cursor borrows, or
// nil.
func (c *Cursor) GetDecodedBlockCache() *block.DecodedBlockCache {
	return c.decodedBlocks
}

// GetStepFactorySet returns the step factory set for the cursor.
func (c *Cursor) GetStepFactorySet() (sfs *block_transform.StepFactorySet) {
	return c.sfs
}

// SetStepFactorySet sets the step factory set for the cursor.
func (c *Cursor) SetStepFactorySet(sfs *block_transform.StepFactorySet) {
	c.sfs = sfs
}

// Unmarshal unmarshals a block at the position.
// Returns nil if the ref is empty or the block not found.
func (c *Cursor) Unmarshal(
	ctx context.Context,
	ctor func() block.Block,
) (block.Block, error) {
	// Resolve the cursor's root block before decoding it.
	rr := c.ref.GetRootRef()
	if rr.GetEmpty() {
		return nil, nil
	}

	// Unmarshal the root block with the cursor's decoded-block cache.
	ctx = block.WithDecodedBlockCache(ctx, c.decodedBlocks)
	_, cursor := c.BuildTransactionAtRef(nil, rr)
	return cursor.Unmarshal(ctx, ctor)
}

// Release releases cursor resources.
func (c *Cursor) Release() {
	if c == nil {
		return
	}
	c.decodedBlocks = nil
	if c.rel != nil {
		c.rel()
	}
}

// clone returns a base copy of the cursor.
func (c *Cursor) clone() *Cursor {
	return &Cursor{
		le:               c.le,
		sfs:              c.sfs,
		bus:              c.bus,
		transformConf:    c.transformConf.Clone(),
		transformConfID:  c.transformConfID,
		earlierConfs:     c.earlierConfs,
		bkt:              c.bkt,
		xfrm:             c.xfrm,
		ref:              c.ref.Clone(),
		opArgs:           c.opArgs.CloneVT(),
		decodedBlocks:    c.decodedBlocks,
		bucketIDOverride: c.bucketIDOverride,
		transactionStore: c.transactionStore,
		storeWrappers:    c.storeWrappers,
	}
}
