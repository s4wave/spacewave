package world

import (
	"testing"

	"github.com/aperturerobotics/cayley/quad"
)

// BenchmarkQuadMatchesFilter tests one stored quad against a filter that sets
// its subject and predicate, as a typed relationship lookup does per quad read.
func BenchmarkQuadMatchesFilter(b *testing.B) {
	// Match a quad on two of its fields.
	q := quad.Quad{Subject: quad.IRI("goals/01jexample"), Predicate: quad.IRI("type"), Object: quad.IRI("types/glados/goal")}
	filter := quad.Quad{Subject: quad.IRI("goals/01jexample"), Predicate: quad.IRI("type")}

	// Count the allocations per quad read.
	b.ReportAllocs()
	for b.Loop() {
		if !quadMatchesFilter(q, filter) {
			b.Fatal("filter missed its quad")
		}
	}
}

// BenchmarkQuadEqual compares two equal relationships, as a rename does for
// each edge it looks for.
func BenchmarkQuadEqual(b *testing.B) {
	// Compare a quad with itself.
	q := quad.Quad{Subject: quad.IRI("goals/01jexample"), Predicate: quad.IRI("type"), Object: quad.IRI("types/glados/goal")}

	// Count the allocations per comparison.
	b.ReportAllocs()
	for b.Loop() {
		if !QuadEqual(q, q) {
			b.Fatal("a quad differs from itself")
		}
	}
}
