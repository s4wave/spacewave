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
	// Body is the transformed root block data when the object exists. Readers
	// share these bytes, so nobody may change them.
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

	// keep stores the body's block once its decoder knows the block's refs,
	// set when the store served the block without them; see
	// block.Cursor.FetchWithKeep. It never crosses a process boundary.
	keep func(context.Context, block.Edges)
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
			return readObjectBodyFrom(ctx, ws, root, keys[i], ctor)
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return bodies, nil
}

// RootErr returns block.NotFoundError naming the missing root block, or nil
// when the entry carries its body or the object is missing or bare.
func (b *ObjectBody) RootErr() error {
	if b.MissingRoot == nil {
		return nil
	}
	return block.NotFoundError(b.MissingRoot)
}

// keepDecoded hands the edges of blk, the block decoded from b.Body, to the
// store that served it without them, so the store keeps the block instead of
// reading it again on the next lookup.
func (b *ObjectBody) keepDecoded(ctx context.Context, blk any) {
	if b.keep == nil {
		return
	}
	if edges, err := block.ExtractEdges(blk); err == nil {
		b.keep(context.WithoutCancel(ctx), edges)
	}
}

// GetObjectBodiesBatch returns serialized object bodies for object keys, all
// read at one World seqno. Results preserve the requested key order and
// include one missing marker per key that does not exist. Every existing body
// is whole: a body its page withholds is read alone through the object.
// A live engine state, and a transaction or snapshot, is one pinned view, so
// commits during the read do not affect it. Any other state may move between
// pages: the read then starts over, and returns ObjectBodiesBatchRevisionError
// once it has done so MaxObjectBodiesBatchRevisionRetries times.
func GetObjectBodiesBatch(ctx context.Context, ws WorldState, keys []string) ([]*ObjectBody, error) {
	// Collect pages from one World revision, pinning a single ReadView on a
	// live engine state so concurrent commits do not restart multi-page reads.
	if len(keys) == 0 {
		return nil, nil
	}
	view, release, err := ReadView(ctx, ws)
	if err != nil {
		return nil, err
	}
	defer release()
	var bodies []*ObjectBody
	for retry := 0; ; retry++ {
		var err error
		bodies, err = collectObjectBodyPages(ctx, view, keys)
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
		whole, err := readObjectBodyEntry(ctx, view, body.ObjectKey)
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
	// Read the snapshot seqno.
	if len(keys) == 0 {
		return nil, 0, 0, nil
	}
	seqno, err := ws.GetSeqno(ctx)
	if err != nil {
		return nil, 0, 0, err
	}

	// Read each body through one World storage cursor until the page is full.
	var bodies []*ObjectBody
	var consumed uint32
	err = ws.AccessWorldState(ctx, nil, func(root *bucket_lookup.Cursor) error {
		var err error
		bodies, consumed, err = getObjectBodiesBatchPageIndexed(ctx, keys, byteBudget, width, func(ctx context.Context, i int) (*ObjectBody, error) {
			return readObjectBodyFrom(ctx, ws, root, keys[i], nil)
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
