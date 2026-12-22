package kvtx_block

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestPageTreeFlushSurvivesDetach copies a block graph after a page tree in it
// flushed, and finds the flushed key in the copy. The flush replaces the block
// at the tree's attached cursor, so the parent must take the replacement.
func TestPageTreeFlushSurvivesDetach(t *testing.T) {
	// Open a page tree inside a larger block graph.
	ctx := t.Context()
	_, bcs := block.NewTransaction(block_mock.NewMockStore(0), nil, nil, nil)
	kv := NewKeyValueStore(KVImplType_KV_IMPL_TYPE_PAGE_TREE)
	bcs.SetBlock(kv, true)
	tree, err := kv.BuildKvTransaction(ctx, bcs, true)
	if err != nil {
		t.Fatal(err)
	}

	// Flush one key without storing the graph.
	if err := tree.Set(ctx, []byte("key"), []byte("value")); err != nil {
		t.Fatal(err)
	}
	if err := tree.(interface{ Flush(context.Context) error }).Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// Read the key from a copy of the graph.
	next := bcs.DetachRecursive(false, true, false)
	read, err := BuildKvTransaction(ctx, next, false)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Discard()
	if value, found, err := read.Get(ctx, []byte("key")); err != nil || !found || string(value) != "value" {
		t.Fatalf("copied tree returned %q, found %v, error %v", value, found, err)
	}
}
