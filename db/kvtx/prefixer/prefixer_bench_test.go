package kvtx_prefixer

import (
	"context"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	sinmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

type noopBatchTx struct {
	kvtx.Tx
}

func (noopBatchTx) ApplyWriteBatch(_ context.Context, _ []kvtx.WriteBatchEntry) error {
	return nil
}

func BenchmarkPrefixer(b *testing.B) {
	ctx := context.Background()
	store := NewPrefixer(sinmem.NewStore(), []byte("space/bucket/v1/"))
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		b.Fatal(err)
	}
	keys := make([][]byte, 64)
	entries := make([]kvtx.WriteBatchEntry, 64)
	for i := range 64 {
		k := []byte(fmt.Sprintf("object-key-%04d", i))
		keys[i] = k
		entries[i] = kvtx.WriteBatchEntry{Key: k, Value: []byte("payload")}
		if err := tx.Set(ctx, k, []byte("payload")); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		b.Fatal(err)
	}

	b.Run("Get", func(b *testing.B) {
		rtx, err := store.NewTransaction(ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		defer rtx.Discard()
		b.ReportAllocs()
		for b.Loop() {
			if _, ok, err := rtx.Get(ctx, keys[0]); err != nil || !ok {
				b.Fatalf("Get: ok=%v err=%v", ok, err)
			}
		}
	})

	b.Run("GetBatch_64", func(b *testing.B) {
		rtx, err := store.NewTransaction(ctx, false)
		if err != nil {
			b.Fatal(err)
		}
		defer rtx.Discard()
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := kvtx.GetBatch(ctx, rtx, keys); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ApplyWriteBatch_64", func(b *testing.B) {
		wb := &writeBatchTx{
			tx:    newTx(nil, []byte("space/bucket/v1/")),
			batch: noopBatchTx{},
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := wb.ApplyWriteBatch(ctx, entries); err != nil {
				b.Fatal(err)
			}
		}
	})
}
