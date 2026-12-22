package bucket_lookup

import (
	"context"
	"sync"
	"testing"

	"github.com/sirupsen/logrus"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
)

// putRecorder records the entries of every batch put.
type putRecorder struct {
	block.StoreOps
	mtx  sync.Mutex
	puts map[string]*block.PutBatchEntry
}

func (s *putRecorder) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	s.mtx.Lock()
	for _, entry := range entries {
		s.puts[entry.Ref.MarshalString()] = entry
	}
	s.mtx.Unlock()
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// TestCopyObjectNamesCrossBucketRoot checks that a copied block that asserts
// its refs also names the root of another bucket it references, which the
// destination's collector holds by that name alone.
func TestCopyObjectNamesCrossBucketRoot(t *testing.T) {
	// Store a ref to another bucket's root in the source.
	ctx, le := t.Context(), logrus.NewEntry(logrus.New())
	root, err := block.BuildBlockRef([]byte("another bucket's root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	src := block_mock.NewMockStore(0)
	ref, _, err := block.PutBlock(ctx, src, &bucket.ObjectRef{BucketId: "other", RootRef: root})
	if err != nil {
		t.Fatal(err)
	}

	// Copy the object to a store that records its puts.
	dst := &putRecorder{StoreOps: block_mock.NewMockStore(0), puts: make(map[string]*block.PutBatchEntry)}
	srcCursor := NewCursor(ctx, nil, le, nil, src, nil, &bucket.ObjectRef{RootRef: ref}, &bucket.BucketOpArgs{BucketId: "src"}, nil)
	defer srcCursor.Release()
	dstCursor := NewCursor(ctx, nil, le, nil, dst, nil, &bucket.ObjectRef{}, &bucket.BucketOpArgs{BucketId: "dst"}, nil)
	defer dstCursor.Release()
	if _, _, err := CopyObjectToBucketWithStats(ctx, dstCursor, srcCursor, func() block.Block { return &bucket.ObjectRef{} }, 1, false, nil); err != nil {
		t.Fatal(err)
	}

	// The put asserts its refs, so they must include the held root.
	put := dst.puts[ref.MarshalString()]
	if put == nil || !put.RefsKnown {
		t.Fatalf("copied %d blocks, want the source block with known refs", len(dst.puts))
	}
	if len(put.HeldRefs) != 1 || !put.HeldRefs[0].EqualsRef(root) {
		t.Fatalf("copied with held refs %v, want the other bucket's root", put.HeldRefs)
	}
}
