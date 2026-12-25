package world_block_test

import (
	"context"
	"strconv"
	"testing"
)

// BenchmarkLookupGraphQuadsBatchScaling reads seven relationships of each root
// in one batch at two sizes, so a cost per root that grows with the batch shows
// as a time and allocation ratio above the ratio of the sizes.
func BenchmarkLookupGraphQuadsBatchScaling(b *testing.B) {
	for _, roots := range []int{100, 1000} {
		b.Run("roots="+strconv.Itoa(roots), func(b *testing.B) {
			// Build a World with seven relationships per root.
			ctx := context.Background()
			ws, filters, cleanup := setupRelationshipFanoutBenchWorld(ctx, b, roots)
			defer cleanup()

			// Read every relationship in one batch.
			b.ReportAllocs()
			for b.Loop() {
				results, err := ws.LookupGraphQuadsBatch(ctx, filters, 16)
				if err != nil {
					b.Fatal(err)
				}
				if len(results) != len(filters) {
					b.Fatalf("got %d results, want %d", len(results), len(filters))
				}
			}
		})
	}
}
