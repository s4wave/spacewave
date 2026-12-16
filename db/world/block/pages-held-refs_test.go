package world_block

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestWalkUnflushedPagesIgnoresHeldRefs checks the page walk follows a kept
// page's child refs and not its held-only refs, which name blocks outside the
// World's pages, such as cross-bucket roots, even when pages keeps them.
func TestWalkUnflushedPagesIgnoresHeldRefs(t *testing.T) {
	// Open a pending store to keep the pages.
	ctx := t.Context()
	pages := block.NewPendingStore(block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0), 1<<20)

	// Build keepable page entries of a kind and ref lists.
	entry := func(name string, kind block.BlockKind, refs, held []*block.BlockRef) *block.PutBatchEntry {
		data := []byte("walk held refs " + name)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &block.PutBatchEntry{Ref: ref, Data: data, Kind: kind, Refs: refs, HeldRefs: held, RefsKnown: true}
	}

	// Keep a root page with a child page, and a held target kept as a page too.
	child := entry("child", kindObject, nil, nil)
	heldTarget := entry("held target", kindObject, nil, nil)
	root := entry("root", kindObject, []*block.BlockRef{child.Ref}, []*block.BlockRef{heldTarget.Ref})
	if _, err := pages.PutBlockBatch(ctx, []*block.PutBatchEntry{child, heldTarget, root}); err != nil {
		t.Fatal(err)
	}

	// Walk from the root page.
	var visited []*block.BlockRef
	err := WalkUnflushedPages(ctx, pages, nil, []*block.BlockRef{root.Ref}, func(p Page, size int) {
		visited = append(visited, p.Ref)
	})
	if err != nil {
		t.Fatal(err)
	}

	// The walk visits the root and its child, and not the held target.
	if len(visited) != 2 || !visited[0].EqualsRef(root.Ref) || !visited[1].EqualsRef(child.Ref) {
		t.Fatalf("visited %v; want the root then its child", visited)
	}
}
