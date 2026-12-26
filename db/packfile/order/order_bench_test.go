package order

import (
	"context"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

type benchChildLists struct {
	children map[string][]*block.BlockRef
}

func (b *benchChildLists) GetChildren(_ context.Context, ref *block.BlockRef) ([]*block.BlockRef, bool, error) {
	ch := b.children[refKey(ref)]
	return ch, len(ch) > 0, nil
}

func BenchmarkBlockRefsSortChildren(b *testing.B) {
	ctx := context.Background()
	rootHash, err := hash.Sum(hash.HashType_HashType_SHA256, []byte("root"))
	if err != nil {
		b.Fatal(err)
	}
	rootRef := &block.BlockRef{Hash: rootHash}
	kids := make([]*block.BlockRef, 64)
	for i := range kids {
		h, err := hash.Sum(hash.HashType_HashType_SHA256, []byte(fmt.Sprintf("child-%03d", i)))
		if err != nil {
			b.Fatal(err)
		}
		kids[i] = &block.BlockRef{Hash: h}
	}
	lists := &benchChildLists{
		children: map[string][]*block.BlockRef{
			refKey(rootRef): kids,
		},
	}
	refs := append([]*block.BlockRef{rootRef}, kids...)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := BlockRefs(ctx, lists, refs)
		if err != nil || len(got) != len(refs) {
			b.Fatalf("BlockRefs: len=%d err=%v", len(got), err)
		}
	}
}
