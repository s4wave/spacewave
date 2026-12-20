package world

import (
	"context"
	"errors"
	"math"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
)

// ObjectBodiesBatchByteBudget is the encoded-size budget shared by body batch
// requests and responses. One page must fit in a single starpc frame, which is
// capped at 10,000,000 bytes, with room for the packet envelope. A body whose
// entry alone exceeds the budget is withheld. See ObjectBody.WithheldSize.
const ObjectBodiesBatchByteBudget = 8 << 20

// ObjectBody contains the serialized root body for one object key.
type ObjectBody struct {
	// ObjectKey is the requested object key.
	ObjectKey string
	// Body is the transformed root block data when the object exists.
	Body []byte
	// Rev is the object revision observed with Body.
	Rev uint64
	// ModSeqno is the World seqno after the last commit that changed the
	// object. Zero when the object state does not report it.
	ModSeqno uint64
	// Exists reports whether the object key exists.
	Exists bool
	// WithheldSize is the length of a body left out of its page because the
	// entry alone exceeds the page budget. Body is then empty. Zero for a
	// body the page carries. LookupObjectBodyEntry reads a withheld body
	// alone.
	WithheldSize uint64
	// MissingRoot is the object's root block ref when the object exists but
	// storage no longer holds that block. Body is then empty. Nil for a bare
	// object, whose root ref is empty. A single-object read reports it as
	// block.NotFoundError; a batch reports it per entry, so one lost block
	// does not hide the others.
	MissingRoot *block.BlockRef
	// Unchanged reports that the object still exists at the caller's verified
	// (Rev, ModSeqno) on a read-only snapshot, so the root block body fetch
	// was skipped and Body is empty. Full reads leave Unchanged false.
	Unchanged bool

	// rootHash hashes the object's root ref, bucket ID, and transform config
	// for ObjectBodyCursor verification across snapshots.
	rootHash uint64

	// keep stores the body's block once its decoder knows the block's refs,
	// set when the store served the block without them; see
	// block.Cursor.FetchWithKeep. It never crosses a process boundary.
	keep func(context.Context, []*block.BlockRef)
	// decoded is the body decoded with an ObjectBodyDecoder caller's
	// constructor, in place of Body. It never crosses a process boundary.
	decoded block.Block
}

// ObjectBodyDecoder is an optional WorldState interface for a state that reads
// object root blocks in process. A wrapper records and checks the keys as it
// does for a page. A state that refuses raw World access, or that reads blocks
// across a process boundary, does not implement it.
type ObjectBodyDecoder interface {
	// DecodeObjectBodies answers keys as GetObjectBodiesBatch does, in order
	// and at one World revision, but decodes each existing body with ctor
	// through the block cursor instead of returning its bytes, so the
	// decoded-block cache answers a repeated read without the store. Each
	// body belongs to the caller unless its type declares
	// block.DecodedBlockShareable. ok is false when the state cannot decode
	// in process, and the caller then reads bytes.
	DecodeObjectBodies(ctx context.Context, keys []string, ctor func() block.Block) (bodies []*ObjectBody, ok bool, err error)
}

// DecodeObjectBodies decodes the bodies of keys through ws when ws implements
// ObjectBodyDecoder. ok is false when it does not or cannot decode in process.
func DecodeObjectBodies(ctx context.Context, ws WorldState, keys []string, ctor func() block.Block) ([]*ObjectBody, bool, error) {
	decoder, ok := ws.(ObjectBodyDecoder)
	if !ok {
		return nil, false, nil
	}
	return decoder.DecodeObjectBodies(ctx, keys, ctor)
}

// LookupObjectBodiesDecoded implements ObjectBodyDecoder for a store that reads
// one revision in process, such as a block World state. It reads each body as
// LookupObjectBodiesPage does, through one World storage cursor with up to
// width lookups in flight, and decodes it with ctor. Every body is answered,
// since no page envelope bounds an in-process result.
func LookupObjectBodiesDecoded(ctx context.Context, ws WorldState, keys []string, ctor func() block.Block, width int) ([]*ObjectBody, error) {
	// An empty request reads nothing.
	if len(keys) == 0 {
		return nil, nil
	}

	// Decode every body through one storage cursor with width in flight.
	var bodies []*ObjectBody
	err := ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		var err error
		bodies, _, err = getObjectBodiesBatchPageIndexed(ctx, keys, math.MaxInt, width, func(ctx context.Context, i int) (*ObjectBody, error) {
			return readObjectBodyFrom(ctx, ws, root, keys[i], ObjectBodyVersion{}, 0, ctor)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return bodies, nil
}

// ConditionalObjectBodyBatcher is an optional interface implemented by
// WorldStates that can skip root block body fetches for read-only objects
// whose current authorized (Rev, ModSeqno) matches the caller's verified
// version. Implementations must always perform full reads on write states,
// when ModSeqno stamping is disabled, or when known is empty or zero at an
// index.
type ConditionalObjectBodyBatcher interface {
	// GetObjectBodiesBatchPageConditional reads one page of object bodies,
	// skipping root block fetches where known[i] is non-zero and matches the
	// authorized object's current (Rev, ModSeqno) on a read-only snapshot.
	GetObjectBodiesBatchPageConditional(
		ctx context.Context,
		keys []string,
		known []ObjectBodyVersion,
		byteBudget int,
	) (bodies []*ObjectBody, consumed uint32, seqno uint64, err error)
}

// GetObjectBodiesBatchPageConditional reads one page of object bodies from ws,
// using ConditionalObjectBodyBatcher when ws supports it and known is
// non-empty, and otherwise falling back to a full GetObjectBodiesBatchPage.
func GetObjectBodiesBatchPageConditional(
	ctx context.Context,
	ws WorldState,
	keys []string,
	known []ObjectBodyVersion,
	byteBudget int,
) ([]*ObjectBody, uint32, uint64, error) {
	if len(known) == 0 || !ws.GetReadOnly() {
		return ws.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
	}
	if batcher, ok := ws.(ConditionalObjectBodyBatcher); ok {
		return batcher.GetObjectBodiesBatchPageConditional(ctx, keys, known, byteBudget)
	}
	return ws.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
}

// RootErr returns block.NotFoundError naming the missing root block, or nil
// when the entry carries its body or the object is missing or bare.
func (b *ObjectBody) RootErr() error {
	if b.MissingRoot == nil {
		return nil
	}
	return block.NotFoundError(b.MissingRoot)
}

// keepDecoded hands the refs of blk, the block decoded from b.Body, to the
// store that served it without them, so the store keeps the block instead of
// reading it again on the next lookup.
func (b *ObjectBody) keepDecoded(ctx context.Context, blk any) {
	if b.keep == nil {
		return
	}
	if refs, err := block.ExtractBlockRefs(blk); err == nil {
		b.keep(context.WithoutCancel(ctx), refs)
	}
}

// GetObjectBodiesBatch returns serialized object bodies for object keys, all
// read at one World seqno. Results preserve the requested key order and
// include one missing marker per key that does not exist. Every existing body
// is whole: a body its page withholds is read alone through the object.
// Returns ObjectBodiesBatchRevisionError when writes keep landing between
// pages.
func GetObjectBodiesBatch(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, error) {
	// Collect pages from one World revision, restarting when it moves.
	if len(keys) == 0 {
		return nil, nil
	}
	var bodies []*ObjectBody
	for retry := 0; ; retry++ {
		var err error
		bodies, err = collectObjectBodyPages(ctx, ws, keys)
		if err == nil {
			break
		}
		var revisionErr *ObjectBodiesBatchRevisionError
		if !errors.As(err, &revisionErr) {
			return nil, err
		}
		revisionErr.Retries = retry
		if retry == MaxObjectBodiesBatchRevisionRetries {
			return nil, revisionErr
		}
	}

	// Read each withheld body alone. Its root block may be lost by then, which
	// marks only its own entry.
	for i, body := range bodies {
		if body.WithheldSize == 0 {
			continue
		}
		whole, err := readObjectBodyEntry(ctx, ws, body.ObjectKey)
		if err != nil {
			return nil, err
		}
		bodies[i] = whole
	}
	return bodies, nil
}

// collectObjectBodyPages reads every page of keys and requires one seqno.
func collectObjectBodyPages(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, error) {
	out := make([]*ObjectBody, 0, len(keys))
	var worldSeqno uint64
	for start := 0; start < len(keys); {
		page, consumed, seqno, err := ws.GetObjectBodiesBatchPage(ctx, keys[start:], ObjectBodiesBatchByteBudget)
		if err != nil {
			return nil, err
		}
		if start == 0 {
			worldSeqno = seqno
		} else if seqno != worldSeqno {
			return nil, &ObjectBodiesBatchRevisionError{Expected: worldSeqno, Got: seqno}
		}
		out = append(out, page...)
		if consumed == 0 {
			break
		}
		start += int(consumed)
	}
	return out, nil
}

// LookupObjectBodiesPage implements WorldStateObject.GetObjectBodiesBatchPage
// for a store without a batch read: it reads the seqno, then each body
// through one World storage cursor held for the page, with up to width lookups
// in flight. Call it only on a store that reads one revision, such as a
// transaction, and pass a width above 1 only when the store serves concurrent
// reads, such as a read-only block World state. A width of 1 reads one body at
// a time on the caller's goroutine.
func LookupObjectBodiesPage(
	ctx context.Context,
	ws WorldState,
	keys []string,
	byteBudget int,
	width int,
) ([]*ObjectBody, uint32, uint64, error) {
	return LookupObjectBodiesPageConditional(ctx, ws, keys, nil, byteBudget, width)
}

// LookupObjectBodiesPageConditional is LookupObjectBodiesPage with optional
// per-key verified versions. On a read-only snapshot, an object whose current
// authorized (Rev, ModSeqno) matches a non-zero known[i] (with ModSeqno <=
// page seqno) skips its root block fetch and sets Unchanged. Write states or
// empty/zero known entries always perform full body reads.
func LookupObjectBodiesPageConditional(
	ctx context.Context,
	ws WorldState,
	keys []string,
	known []ObjectBodyVersion,
	byteBudget int,
	width int,
) ([]*ObjectBody, uint32, uint64, error) {
	// Read the snapshot seqno and check whether conditional skipping applies.
	if len(keys) == 0 {
		return nil, 0, 0, nil
	}
	seqno, err := ws.GetSeqno(ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	allowSkip := ws.GetReadOnly() && len(known) > 0 && seqno > 0

	// Read each body through one World storage cursor until the page is full.
	var bodies []*ObjectBody
	var consumed uint32
	err = ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		var err error
		bodies, consumed, err = getObjectBodiesBatchPageIndexed(ctx, keys, byteBudget, width, func(ctx context.Context, i int) (*ObjectBody, error) {
			var kv ObjectBodyVersion
			if allowSkip && i < len(known) {
				kv = known[i]
			}
			return readObjectBodyFrom(ctx, ws, root, keys[i], kv, seqno, nil)
		})
		return err
	})
	if err != nil {
		return nil, 0, 0, err
	}
	return bodies, consumed, seqno, nil
}

// getObjectBodiesBatchPage answers keys in order until the page reaches
// byteBudget, reading through a lookahead of width. It returns only after
// every lookup it started has ended, so none outlives the caller's cursor.
func getObjectBodiesBatchPage(
	ctx context.Context,
	keys []string,
	byteBudget int,
	width int,
	lookup func(context.Context, string) (*ObjectBody, error),
) ([]*ObjectBody, uint32, error) {
	return getObjectBodiesBatchPageIndexed(ctx, keys, byteBudget, width, func(ctx context.Context, i int) (*ObjectBody, error) {
		return lookup(ctx, keys[i])
	})
}

// getObjectBodiesBatchPageIndexed answers keys by position until the page
// reaches byteBudget, reading through a lookahead of width.
func getObjectBodiesBatchPageIndexed(
	ctx context.Context,
	keys []string,
	byteBudget int,
	width int,
	lookup func(context.Context, int) (*ObjectBody, error),
) ([]*ObjectBody, uint32, error) {
	// Answer each key in order from the lookahead until the page is full.
	ahead := newBodyLookahead(ctx, len(keys), width, lookup)
	defer ahead.close()
	out := make([]*ObjectBody, 0, len(keys))
	encodedSize := 0
	for i := range keys {
		if len(out) > 0 && encodedSize >= byteBudget {
			return out, uint32(i), nil
		}
		result, err := ahead.result(i)
		if err != nil {
			return nil, 0, err
		}
		resultSize := objectBodyEncodedSize(result)
		if resultSize > byteBudget {
			result.WithheldSize, result.Body, result.keep = uint64(len(result.Body)), nil, nil
			resultSize = objectBodyEncodedSize(result)
		}
		if len(out) > 0 && encodedSize+resultSize > byteBudget {
			return out, uint32(i), nil
		}
		out = append(out, result)
		encodedSize += resultSize
	}
	return out, 0, nil
}

// objectBodyEncodedSize matches the generated protobuf size of one repeated
// ObjectBody response entry, including its key, body, exists flag, revision,
// ModSeqno, withheld size, missing root ref, and the enclosing
// repeated-message tag and length.
func objectBodyEncodedSize(body *ObjectBody) int {
	// Measure the length-delimited key and body fields.
	if body == nil {
		return 0
	}
	bodySize := 0
	if len(body.ObjectKey) > 0 {
		bodySize += 1 + protoVarintSize(uint64(len(body.ObjectKey))) + len(body.ObjectKey)
	}
	if len(body.Body) > 0 {
		bodySize += 1 + protoVarintSize(uint64(len(body.Body))) + len(body.Body)
	}

	// Measure the scalar fields, then the enclosing protobuf entry.
	if body.Exists {
		bodySize += 2
	}
	if body.Rev != 0 {
		bodySize += 1 + protoVarintSize(body.Rev)
	}
	if body.ModSeqno != 0 {
		bodySize += 1 + protoVarintSize(body.ModSeqno)
	}
	if body.WithheldSize != 0 {
		bodySize += 1 + protoVarintSize(body.WithheldSize)
	}
	if body.MissingRoot != nil {
		refSize := body.MissingRoot.SizeVT()
		bodySize += 1 + protoVarintSize(uint64(refSize)) + refSize //nolint:gosec // an encoded size is non-negative
	}
	if body.Unchanged {
		bodySize += 2
	}
	return 1 + protoVarintSize(uint64(bodySize)) + bodySize
}

func protoVarintSize(value uint64) int {
	size := 1
	for value >= 128 {
		value >>= 7
		size++
	}
	return size
}

// ObjectBodyResult contains a typed body or a missing marker for one object
// key.
type ObjectBodyResult[T block.Block] struct {
	// ObjectKey is the requested object key.
	ObjectKey string
	// Body is the decoded object body when the object exists.
	Body T
	// Exists reports whether the object key exists.
	Exists bool
	// MissingRoot is the object's root block ref when the object exists but
	// storage no longer holds that block. Body is then nil.
	MissingRoot *block.BlockRef
}

// LookupObjectBodies looks up and unmarshals object bodies for the given keys.
// Results preserve the requested key order and include a zero Body with
// Exists=false for missing objects, and a nil Body with MissingRoot set for
// an object whose root block is lost.
func LookupObjectBodies[T any, PT block.Ptr[T]](
	ctx context.Context,
	ws WorldState,
	objKeys []string,
) ([]*ObjectBodyResult[PT], error) {
	// Decode the bodies in process when the state can, so the decoded-block
	// cache answers repeats. Otherwise fetch serialized bodies in key order.
	ctor := func() block.Block { return PT(new(T)) }
	bodies, decoded, err := DecodeObjectBodies(ctx, ws, objKeys, ctor)
	if err == nil && !decoded {
		bodies, err = GetObjectBodiesBatch(ctx, ws, objKeys)
	}
	if err != nil {
		return nil, err
	}

	// Decode existing object bodies while retaining missing markers.
	results := make([]*ObjectBodyResult[PT], len(bodies))
	for i, body := range bodies {
		result := &ObjectBodyResult[PT]{
			ObjectKey:   body.ObjectKey,
			Exists:      body.Exists,
			MissingRoot: body.MissingRoot,
		}
		if body.decoded != nil {
			out, ok := body.decoded.(PT)
			if !ok {
				return nil, block.ErrUnexpectedType
			}
			result.Body = out
			results[i] = result
			continue
		}
		if body.Exists && body.MissingRoot == nil {
			result.Body = PT(new(T))
		}
		if body.Exists && body.Body != nil {
			if err := result.Body.UnmarshalVT(body.Body); err != nil {
				return nil, err
			}
			body.keepDecoded(ctx, result.Body)
		}
		results[i] = result
	}
	return results, nil
}
