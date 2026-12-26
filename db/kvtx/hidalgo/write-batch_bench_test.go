package kvtx_hidalgo

import (
	"context"
	"fmt"
	"testing"

	kv "github.com/aperturerobotics/cayley/kv/flat"
	"github.com/s4wave/spacewave/db/kvtx"
	sinmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

type benchBatchTx struct {
	kvtx.Tx
}

func (benchBatchTx) ApplyWriteBatch(_ context.Context, _ []kvtx.WriteBatchEntry) error {
	return nil
}

func BenchmarkBufferedTxGetBatchEmptyPending(b *testing.B) {
	ctx := context.Background()
	base := sinmem.NewStore()
	wtx, err := base.NewTransaction(ctx, true)
	if err != nil {
		b.Fatal(err)
	}
	keys := make([]kv.Key, 64)
	for i := range 64 {
		k := []byte(fmt.Sprintf("triple-%04d", i))
		keys[i] = kv.Key(k)
		if err := wtx.Set(ctx, k, []byte("v")); err != nil {
			b.Fatal(err)
		}
	}
	if err := wtx.Commit(ctx); err != nil {
		b.Fatal(err)
	}

	rtx, err := base.NewTransaction(ctx, false)
	if err != nil {
		b.Fatal(err)
	}
	defer rtx.Discard()
	bt := &bufferedTx{
		Tx:      NewTx(rtx),
		batch:   benchBatchTx{Tx: rtx},
		pending: make(map[string]kvtx.WriteBatchEntry),
	}

	b.ReportAllocs()
	for b.Loop() {
		vals, err := bt.GetBatch(ctx, keys)
		if err != nil || len(vals) != 64 {
			b.Fatalf("len=%d err=%v", len(vals), err)
		}
	}
}
