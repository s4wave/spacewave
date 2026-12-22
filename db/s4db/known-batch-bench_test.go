package s4db

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// BenchmarkWriteBatchRead measures the batch reads of a write transaction, which
// remember each key's metadata for the commit.
func BenchmarkWriteBatchRead(b *testing.B) {
	for _, n := range []int{16, 256, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			// Store the keys the transactions read.
			ctx := block.WithBackground(b.Context())
			db, err := Open(filepath.Join(b.TempDir(), "known.s4wave"), Options{CacheBytes: 4 << 20})
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			keys := make([][]byte, n)
			for i := range keys {
				keys[i] = fmt.Appendf(nil, "key/%08d", i)
			}
			open := func(ctx context.Context) (kvtx.Tx, error) { return db.NewTransaction(ctx, true) }
			if err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
				for _, key := range keys {
					if err := tx.Set(ctx, key, key); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				b.Fatal(err)
			}

			// Read them all in one batch per transaction.
			b.ReportAllocs()
			for b.Loop() {
				tx, err := db.NewTransaction(ctx, true)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := tx.(*Tx).ExistsBatch(ctx, keys); err != nil {
					b.Fatal(err)
				}
				tx.Discard()
			}
		})
	}
}
