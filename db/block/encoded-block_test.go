package block_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
)

// putRecorder records every block a buffered store drains into it.
type putRecorder struct {
	block.StoreOps
	// puts maps a marshaled reference to the entry that stored it.
	puts map[string]*block.PutBatchEntry
}

// newPutRecorder returns a recorder over an empty in-memory store.
func newPutRecorder() *putRecorder {
	return &putRecorder{StoreOps: block_mock.NewMockStore(0), puts: make(map[string]*block.PutBatchEntry)}
}

// PutBlockBatch records and stores the entries.
func (r *putRecorder) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	for _, entry := range entries {
		r.puts[entry.Ref.MarshalString()] = entry
	}
	return r.StoreOps.PutBlockBatch(ctx, entries)
}

// sharedBlock is a finished block that shares its encoding with a write.
type sharedBlock struct {
	*block_mock.Example
	// data is the encoding.
	data []byte
	// refs are the block's references.
	refs []*block.BlockRef
}

// newSharedBlock returns a block that encodes msg and refers to refs.
func newSharedBlock(t *testing.T, msg string, refs ...*block.BlockRef) *sharedBlock {
	// Encode the message once and keep the bytes.
	body := block_mock.NewExample(msg)
	data, err := body.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return &sharedBlock{Example: body, data: data, refs: refs}
}

// SharedEncoding returns the block's own bytes.
func (b *sharedBlock) SharedEncoding() ([]byte, error) { return b.data, nil }

// GetBlockRefs returns fresh copies of the block's references by index.
func (b *sharedBlock) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	out := make(map[uint32]*block.BlockRef, len(b.refs))
	for i, ref := range b.refs {
		out[uint32(i)] = ref.Clone() //nolint:gosec // a test block has a few refs
	}
	return out, nil
}

// ApplyBlockRef accepts no reference, since the block is already finished.
func (b *sharedBlock) ApplyBlockRef(uint32, *block.BlockRef) error { return nil }

// GetBlockRefCtor returns no constructor, since no test follows a reference.
func (b *sharedBlock) GetBlockRefCtor(uint32) block.Ctor { return nil }

// _ is a type assertion.
var (
	_ block.BlockWithSharedEncoding = (*sharedBlock)(nil)
	_ block.BlockWithRefs           = (*sharedBlock)(nil)
)

// TestStageBlockMatchesTransaction stores one block through StageBlock and
// through a transaction of its own, with and without a transformer, and expects
// the same reference, bytes and edges to reach the store.
func TestStageBlockMatchesTransaction(t *testing.T) {
	// Encode each block plainly and through a transformer.
	ctx := t.Context()
	gzip, err := transform_gzip.NewGzip(&transform_gzip.Config{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := block.BuildBlockRef([]byte("child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, xfrm := range map[string]block.Transformer{"plain": nil, "gzip": gzip} {
		t.Run(name, func(t *testing.T) {
			for _, blk := range []block.Block{
				block_mock.NewExample("copied"),
				newSharedBlock(t, "shared", child),
			} {
				// Write the block as the root of a transaction.
				want := newPutRecorder()
				tx, cursor := block.NewTransaction(want, xfrm, nil, nil)
				cursor.SetBlock(blk, true)
				wantRef, _, err := tx.Write(ctx, false)
				if err != nil {
					t.Fatal(err)
				}

				// Stage the same block and drain the stage.
				got := newPutRecorder()
				staging, _ := block.NewTransaction(got, xfrm, nil, nil)
				gotRef, err := staging.StageBlock(ctx, got, blk)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.puts) != 0 {
					t.Fatal("staging wrote to the store")
				}
				if _, err := staging.GetStagedStore().Sync(ctx); err != nil {
					t.Fatal(err)
				}

				// Compare what reached the two stores.
				if !gotRef.EqualsRef(wantRef) {
					t.Fatalf("staged %v, a transaction writes %v", gotRef, wantRef)
				}
				a, b := want.puts[wantRef.MarshalString()], got.puts[wantRef.MarshalString()]
				if a == nil || b == nil || !bytes.Equal(a.Data, b.Data) || a.RefsKnown != b.RefsKnown || a.Kind != b.Kind {
					t.Fatalf("staged entry %v, a transaction stores %v", b, a)
				}
				if len(a.Refs) != len(b.Refs) || len(a.Refs) == 1 && !a.Refs[0].EqualsRef(b.Refs[0]) {
					t.Fatalf("staged refs %v, a transaction stores %v", b.Refs, a.Refs)
				}
			}
		})
	}
}

// TestStageBlockKeepsSharedEncoding stages a block that shares its encoding and
// expects the store to receive those very bytes, while a block whose encoding
// may change is copied.
func TestStageBlockKeepsSharedEncoding(t *testing.T) {
	// Stage a block and drain it.
	ctx := t.Context()
	store := newPutRecorder()
	tx, _ := block.NewTransaction(store, nil, nil, nil)
	shared := newSharedBlock(t, "shared")
	ref, err := tx.StageBlock(ctx, store, shared)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.GetStagedStore().Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// Expect the block's own bytes.
	if data := store.puts[ref.MarshalString()].Data; &data[0] != &shared.data[0] {
		t.Fatal("staging copied an encoding that never changes")
	}
}

// TestStageBlockEmpty stages an empty block, which has no reference and
// reaches no store.
func TestStageBlockEmpty(t *testing.T) {
	// Stage a block without content.
	store := newPutRecorder()
	tx, _ := block.NewTransaction(store, nil, nil, nil)
	ref, err := tx.StageBlock(t.Context(), store, &block_mock.Example{})
	if err != nil || ref != nil {
		t.Fatalf("an empty block is at %v: %v", ref, err)
	}
	if tx.GetStagedStore() != nil {
		t.Fatal("an empty block created a stage")
	}
}

// spyReadOnlyTransformer records the input slice backing pointer passed to EncodeBlock.
type spyReadOnlyTransformer struct {
	// seenPtr is the first byte pointer received by EncodeBlock.
	seenPtr *byte
	// seenCap is the capacity of the slice received by EncodeBlock.
	seenCap int
	// readOnly controls whether ReadOnlyEncodeBlock reports true.
	readOnly bool
}

// EncodeBlock records the input slice and returns a fresh encoded copy.
func (s *spyReadOnlyTransformer) EncodeBlock(data []byte) ([]byte, error) {
	if len(data) > 0 {
		s.seenPtr = &data[0]
		s.seenCap = cap(data)
	}
	return append([]byte{0x42}, data...), nil
}

// DecodeBlock strips the test prefix byte.
func (s *spyReadOnlyTransformer) DecodeBlock(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	return bytes.Clone(data[1:]), nil
}

// ReadOnlyEncodeBlock reports whether this test transformer promises read-only input.
func (s *spyReadOnlyTransformer) ReadOnlyEncodeBlock() bool { return s.readOnly }

// TestStageBlockReadOnlyEncodeKeepsSharedEncoding checks that read-only
// transformers receive the capped shared slice while mutating ones get a copy.
func TestStageBlockReadOnlyEncodeKeepsSharedEncoding(t *testing.T) {
	// Prepare a shared block with spare capacity after its encoded length.
	ctx := t.Context()
	shared := newSharedBlock(t, "shared-ro")
	padded := make([]byte, len(shared.data), len(shared.data)+16)
	copy(padded, shared.data)
	shared.data = padded

	// A read-only transformer receives shared.data capped to its length.
	ro := &spyReadOnlyTransformer{readOnly: true}
	roStore := newPutRecorder()
	roTx, _ := block.NewTransaction(roStore, ro, nil, nil)
	if _, err := roTx.StageBlock(ctx, roStore, shared); err != nil {
		t.Fatal(err)
	}
	if ro.seenPtr != &shared.data[0] {
		t.Fatal("read-only transformer copied shared encoding")
	}
	if ro.seenCap != len(shared.data) {
		t.Fatalf("read-only transformer received cap=%d, want %d", ro.seenCap, len(shared.data))
	}

	// A mutating transformer receives a copy instead of shared.data.
	rw := &spyReadOnlyTransformer{readOnly: false}
	rwStore := newPutRecorder()
	rwTx, _ := block.NewTransaction(rwStore, rw, nil, nil)
	if _, err := rwTx.StageBlock(ctx, rwStore, shared); err != nil {
		t.Fatal(err)
	}
	if rw.seenPtr == &shared.data[0] {
		t.Fatal("mutating transformer received shared encoding without a copy")
	}
}
