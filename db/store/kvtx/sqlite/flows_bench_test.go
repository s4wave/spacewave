//go:build !js

package store_kvtx_sqlite

import (
	"context"
	"crypto/rand"
	"testing"
	"time"
)

// BenchmarkSQLiteFamilyFlows measures one write transaction of 50 new random
// keys of 700 B on a store of 20,000 rows, with and without family counting.
func BenchmarkSQLiteFamilyFlows(b *testing.B) {
	for _, on := range []bool{false, true} {
		name := "off"
		if on {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			// Open and seed the store.
			ctx := context.Background()
			var p Pragmas
			if on {
				p.Families = [][]byte{[]byte("b/"), []byte("l/")}
			}
			db, err := OpenWithPragmas(ctx, b.TempDir()+"/bench.db", "bench", p)
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()

			// Seed 20,000 rows in transactions of 500.
			val := make([]byte, 700)
			var sets time.Duration
			put := func(n int) {
				// Write n random keys in one transaction.
				tx, err := db.NewTransaction(ctx, true)
				if err != nil {
					b.Fatal(err)
				}
				defer tx.Discard()
				t0 := time.Now()
				for range n {
					key := append([]byte("b/"), rand.Text()...)
					if err := tx.Set(ctx, key, val); err != nil {
						b.Fatal(err)
					}
				}
				sets += time.Since(t0)
				if err := tx.Commit(ctx); err != nil {
					b.Fatal(err)
				}
			}
			for range 40 {
				put(500)
			}

			// Time the turns, and the Set calls apart from the commit's sync.
			b.ResetTimer()
			sets = 0
			for b.Loop() {
				put(50)
			}
			b.ReportMetric(float64(sets.Nanoseconds())/float64(b.N)/50, "ns/set")
		})
	}
}
