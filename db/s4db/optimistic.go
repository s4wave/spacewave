package s4db

import (
	"bytes"
	"os"
	"slices"
)

// RangesEnv holds the name of the environment variable that selects how an
// optimistic write transaction validates. While it is "off" a transaction
// records each prefix it iterates whole and conflicts on any flush after its
// snapshot. Otherwise it records only the key ranges its iterators visited,
// and a flush conflicts only when the memtable it replaced no longer covers
// the snapshot. Each transaction reads it when it opens.
const RangesEnv = "SPACEWAVE_OPTIMISTIC_RANGES"

// readSet records what an optimistic write transaction read: keys, and the
// key ranges or prefixes it iterated, which cover keys inserted into them
// later.
type readSet struct {
	// keys holds the keys read one at a time.
	keys map[string]struct{}
	// spans holds the key ranges the iterators visited, when ranged is set.
	// Each iterator extends its own span as it moves.
	spans []*keySpan
	// prefixes holds the iterated prefixes, when ranged is not set.
	prefixes [][]byte
	// ranged records visited ranges instead of whole prefixes, and lets a
	// flush the kept memtable covers pass.
	ranged bool
	// all is set when the transaction read the whole store, by counting its
	// keys, or by iterating every key while ranged is not set.
	all bool
}

// keySpan is the key range [lo, hi) an iterator read, every key in it
// present or not. A nil hi has no upper bound.
type keySpan struct {
	// lo is the first key read.
	lo []byte
	// hi is the first key above the range, or nil.
	hi []byte
	// buf holds the bytes of whichever bound the iterator last moved, so
	// a step reuses it instead of allocating.
	buf []byte
}

// rangesOn reports whether RangesEnv selects visited-range validation.
func rangesOn() bool {
	return os.Getenv(RangesEnv) != "off"
}

// newReadSet returns an empty read set, ranged unless RangesEnv is "off".
func newReadSet() *readSet {
	return &readSet{keys: make(map[string]struct{}), ranged: rangesOn()}
}

// addKey records a read of key.
func (r *readSet) addKey(key []byte) {
	r.keys[string(key)] = struct{}{}
}

// addPrefix records an iteration of the whole of prefix.
func (r *readSet) addPrefix(prefix []byte) {
	if len(prefix) == 0 {
		r.all = true
		return
	}
	r.prefixes = append(r.prefixes, bytes.Clone(prefix))
}

// addSpan records a new visited range and returns it for its iterator to
// move.
func (r *readSet) addSpan() *keySpan {
	s := new(keySpan)
	r.spans = append(r.spans, s)
	return s
}

// changedSince reports whether a commit after snap through base changed a
// key reads holds, or whether base cannot tell.
//
// The memtable holds each key's newest change after the last flush with the
// commit that made it, from this handle's commits and the records the tail
// applies alike, and the kept memtable holds the same for the commits after
// the flush before that, through the last flush. So a key changed after snap
// has an entry newer than snap in one of them unless snap predates keptFrom,
// which conflicts, as does any commit after snap for a transaction that read
// everything. Without ranges any flush after snap conflicts.
func changedSince(snap, base *state, reads *readSet) bool {
	// Nothing after the snapshot changes nothing.
	if base.seq == snap.seq {
		return false
	}
	covered := base.keptFrom
	if !reads.ranged {
		covered = base.flushed
	}
	if covered > snap.seq || reads.all {
		return true
	}

	// Test each key read, then each visited range or scanned prefix.
	after := snap.seq
	for key := range reads.keys {
		if base.changedAt([]byte(key), after) {
			return true
		}
	}
	for _, s := range mergeSpans(reads.spans) {
		if base.changedIn(s.lo, s.hi, after) {
			return true
		}
	}
	for _, prefix := range reads.prefixes {
		if base.changedIn(prefix, prefixEnd(prefix), after) {
			return true
		}
	}
	return false
}

// mergeSpans returns spans in key order with overlapping and touching ones
// joined and empty ones left out, so validation steps through each
// memtable entry they cover at most once.
func mergeSpans(spans []*keySpan) []keySpan {
	// Order the nonempty spans by their start.
	out := make([]keySpan, 0, len(spans))
	for _, s := range spans {
		if s.hi == nil || bytes.Compare(s.lo, s.hi) < 0 {
			out = append(out, keySpan{lo: s.lo, hi: s.hi})
		}
	}
	slices.SortFunc(out, func(a, b keySpan) int { return bytes.Compare(a.lo, b.lo) })

	// Join each span that starts at or before the end of the one before.
	merged := out[:0]
	for _, s := range out {
		if n := len(merged); n != 0 {
			last := &merged[n-1]
			if last.hi == nil || bytes.Compare(s.lo, last.hi) <= 0 {
				if last.hi != nil && (s.hi == nil || bytes.Compare(s.hi, last.hi) > 0) {
					last.hi = s.hi
				}
				continue
			}
		}
		merged = append(merged, s)
	}
	return merged
}
