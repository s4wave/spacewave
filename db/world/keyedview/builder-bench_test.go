package keyedview

import (
	"fmt"
	"maps"
	"testing"
)

// BenchmarkBuilderOneChange rebuilds a view after one of its records changes,
// as a feed does per World revision.
func BenchmarkBuilderOneChange(b *testing.B) {
	for _, size := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("records=%d", size), func(b *testing.B) {
			// Build two record sets that differ in one record.
			var encodes int
			records := make(map[string]Record, size)
			for i := range size {
				records[fmt.Sprintf("object/%08d", i)] = &countedRecord{data: "record", encodes: &encodes}
			}
			next := maps.Clone(records)
			next["object/00000007"] = &countedRecord{data: "changed", encodes: &encodes}
			sets := [2]map[string]Record{records, next}

			// Alternate between them through one Builder.
			var builder Builder
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if _, err := builder.Build("scope", sets[i%2]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
