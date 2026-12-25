package world

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// TestPatternSetMatchesScan checks that an indexed set, one with patterns added
// after it was indexed, and a plain scan of the patterns agree on random quads.
func TestPatternSetMatchesScan(t *testing.T) {
	// Draw field values from a small pool, so patterns share fields and match.
	rng := rand.New(rand.NewPCG(3, 4))
	pick := func() string { return "<k" + strconv.Itoa(rng.IntN(12)) + ">" }
	maybe := func() string {
		if rng.IntN(2) == 0 {
			return ""
		}
		return pick()
	}

	// Build sets of many sizes, now and then with a pattern naming no field.
	for size := range 3 * patternsScanned {
		var set patternSet
		add := func() {
			p := newGraphPattern(NewGraphQuad(maybe(), maybe(), maybe(), maybe()))
			if _, ok := p.term(); ok || rng.IntN(20) == 0 {
				set.add(p)
			}
		}
		check := func(state string) {
			t.Helper()
			for range 200 {
				q := NewGraphQuad(pick(), pick(), pick(), maybe())
				want := slices.ContainsFunc(set.list, func(p graphPattern) bool { return p.matches(q) })
				if got := set.matches(q); got != want {
					t.Fatalf("%s set of %d: matches = %v, want %v", state, len(set.list), got, want)
				}
				if got := set.matchesAny([]GraphQuad{q}); got != want {
					t.Fatalf("%s set of %d: matchesAny = %v, want %v", state, len(set.list), got, want)
				}
			}
		}

		// Check it unindexed, indexed, extended, and indexed again.
		for range size {
			add()
		}
		check("unindexed")
		set.index()
		check("indexed")
		for range 5 {
			add()
		}
		check("extended")
		set.index()
		check("reindexed")
	}
}
