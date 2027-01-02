package kvtx_txcache

import (
	"context"
	"fmt"
	"testing"

	sinmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

func BenchmarkTXCacheScanPrefixSorted(b *testing.B) {
	ctx := context.Background()
	base := sinmem.NewStore()
	tx, err := base.NewTransaction(ctx, true)
	if err != nil {
		b.Fatal(err)
	}
	for i := range 200 {
		k := []byte(fmt.Sprintf("pfx/key-%04d", i))
		if err := tx.Set(ctx, k, []byte("value-payload")); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}

	b.Run("clean_overlay_200", func(b *testing.B) {
		rtx, err := base.NewTransaction(ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		defer rtx.Discard()
		cache := NewTXCache(rtx, true)
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			err := cache.scanPrefixSorted(ctx, []byte("pfx/"), false, func(key, value []byte) error {
				count++
				return nil
			})
			if err != nil || count != 200 {
				b.Fatalf("count=%d err=%v", count, err)
			}
		}
	})

	b.Run("with_pending_writes_200", func(b *testing.B) {
		rtx, err := base.NewTransaction(ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		defer rtx.Discard()
		cache := NewTXCache(rtx, true)
		for i := range 50 {
			if err := cache.Set(ctx, []byte(fmt.Sprintf("pfx/new-%04d", i)), []byte("new-val")); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			err := cache.scanPrefixSorted(ctx, []byte("pfx/"), false, func(key, value []byte) error {
				count++
				return nil
			})
			if err != nil || count != 250 {
				b.Fatalf("count=%d err=%v", count, err)
			}
		}
	})
}
