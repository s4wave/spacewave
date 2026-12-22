package bucket_test

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
)

// keepStore serves every block as a peer does that holds it without asserted
// refs, and records the block its reader hands back.
type keepStore struct {
	block.StoreOps
	kept []*block.StoredBlock
}

func (s *keepStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	data, found, err := s.StoreOps.GetBlock(ctx, ref)
	if found {
		block.KeepDecodedRefs(ctx, ref, &block.StoredBlock{Data: data}, func(_ context.Context, kept *block.StoredBlock) {
			s.kept = append(s.kept, kept)
		})
	}
	return data, found, err
}

// TestKeepDecodedRefsNamesCrossBucketRoot checks that a block kept once its
// reader decodes it names the root of another bucket it references. A Volume
// marks the block's list complete from this put, so a root missing here loses
// its holder and could be freed while the block still names it.
func TestKeepDecodedRefsNamesCrossBucketRoot(t *testing.T) {
	// Store a ref to another bucket's root.
	ctx := t.Context()
	root, err := block.BuildBlockRef([]byte("another bucket's root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	st := &keepStore{StoreOps: block_mock.NewMockStore(0)}
	ref, _, err := block.PutBlock(ctx, st, &bucket.ObjectRef{BucketId: "other", RootRef: root})
	if err != nil {
		t.Fatal(err)
	}

	// Decode it as a reader does.
	_, bcs := block.NewTransaction(st, nil, ref, nil)
	if _, err := bcs.Unmarshal(ctx, func() block.Block { return &bucket.ObjectRef{} }); err != nil {
		t.Fatal(err)
	}

	// The kept block asserts its refs, so they must include the held root.
	if len(st.kept) != 1 || !st.kept[0].RefsSource.Asserted() {
		t.Fatalf("kept %d blocks, want one with asserted refs", len(st.kept))
	}
	kept := st.kept[0]
	if len(kept.Refs) != 0 || len(kept.HeldRefs) != 1 || !kept.HeldRefs[0].EqualsRef(root) {
		t.Fatalf("kept walk refs %v and held refs %v, want only the held root", kept.Refs, kept.HeldRefs)
	}
}
