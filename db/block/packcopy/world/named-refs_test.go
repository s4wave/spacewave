package packcopy_world

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/net/hash"
)

// TestDecodeNamesHiddenRefs checks that a block decoded by a type that reports
// no ref still names the block its bytes refer to, and that the right type
// leaves nothing to name.
func TestDecodeNamesHiddenRefs(t *testing.T) {
	// Build a chunked blob, which refers to one chunk.
	child, err := block.BuildBlockRef([]byte("chunk"), &block.PutOpts{HashType: hash.HashType_HashType_BLAKE3})
	if err != nil {
		t.Fatal(err)
	}
	root := &blob.Blob{
		BlobType:   blob.BlobType_BlobType_CHUNKED,
		TotalSize:  5,
		ChunkIndex: &blob.ChunkIndex{Chunks: []*blob.Chunk{{DataRef: child, Size: 5}}},
	}
	data, err := root.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Decode it as a blob, then as plain bytes, a type without refs.
	typer := &Typer{untyped: make(map[string]uint64)}
	right, ok, err := typer.Decode(t.Context(), &nodeType{ctor: blob.NewBlobBlock}, ref, data)
	if err != nil || !ok || len(right.Refs) != 1 || len(right.Named) != 0 {
		t.Fatalf("decoded as a blob: %+v, %t, %v", right, ok, err)
	}
	wrong, ok, err := typer.Decode(t.Context(), &nodeType{ctor: byteslice.NewByteSliceBlock}, ref, data)
	if err != nil || !ok || len(wrong.Refs) != 0 || len(wrong.Named) != 1 || !wrong.Named[0].EqualsRef(child) {
		t.Fatalf("decoded as bytes: %+v, %t, %v; want the chunk named", wrong, ok, err)
	}
}
