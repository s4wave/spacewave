package rendezvous

import (
	"bytes"
	"strconv"
	"testing"
	"time"
)

// benchEntries builds n distinct scope entries with random-key-like sources.
func benchEntries(n int) []Entry {
	entries := make([]Entry, n)
	for i := range entries {
		key := make([]byte, 32)
		key[0], key[1] = byte(i>>8), byte(i)
		entries[i] = Entry{Scope: ScopeSpace, ID: "space-" + strconv.Itoa(i), Key: key}
	}
	return entries
}

// BenchmarkSetMatch10Spaces measures a beacon miss and hit at 10 scopes.
func BenchmarkSetMatch10Spaces(b *testing.B) {
	benchmarkSetMatch(b, 10)
}

// BenchmarkSetMatch500Spaces measures a beacon miss and hit at 500 scopes.
func BenchmarkSetMatch500Spaces(b *testing.B) {
	benchmarkSetMatch(b, 500)
}

// benchmarkSetMatch rebuilds a table of n scopes and measures one live-token
// match and one stranger miss.
func benchmarkSetMatch(b *testing.B, n int) {
	// Build the table once outside the timed loop.
	entries := benchEntries(n)
	now := time.Now()
	s := NewSet()
	s.Rebuild(now, entries)

	// Take the live token of the middle scope and a stranger's token.
	strangerKeys, err := DeriveKeys(bytes.Repeat([]byte{0xEE}, 32))
	if err != nil {
		b.Fatal(err)
	}
	liveKeys, err := DeriveKeys(entries[n/2].Key)
	if err != nil {
		b.Fatal(err)
	}
	live := TokenAt(liveKeys.Token, EpochAt(now))
	stranger := TokenAt(strangerKeys.Token, EpochAt(now))

	// Measure hit and miss with no per-call allocation.
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := s.Match(stranger); ok {
			b.Fatal("stranger matched")
		}
		if _, ok := s.Match(live); !ok {
			b.Fatal("live token missed")
		}
	}
}

// BenchmarkRebuild500Spaces measures one full table rebuild at 500 scopes.
func BenchmarkRebuild500Spaces(b *testing.B) {
	// Build the entries once outside the timed loop.
	entries := benchEntries(500)
	now := time.Now()
	s := NewSet()

	// Measure the rebuild, which swaps one immutable snapshot.
	b.ReportAllocs()
	for b.Loop() {
		s.Rebuild(now, entries)
	}
}
