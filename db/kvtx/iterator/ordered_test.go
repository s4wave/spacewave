package kvtx_iterator

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"

	"gotest.tools/v3/assert"
)

// sortedOps is OrderedOps over a sorted key slice that counts keys delivered.
type sortedOps struct {
	keys []string
	// visited counts keys delivered by ordered scans.
	visited int
	// collected counts unordered ScanPrefixKeys calls.
	collected int
}

// Get returns the key as its own value.
func (s *sortedOps) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	_, found := slices.BinarySearch(s.keys, string(key))
	return key, found, nil
}

// ScanPrefixKeys delivers every key under the prefix in reverse order, to show
// the iterator sorts what it collects.
func (s *sortedOps) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	s.collected++
	for i := len(s.keys) - 1; i >= 0; i-- {
		if bytes.HasPrefix([]byte(s.keys[i]), prefix) {
			if err := cb([]byte(s.keys[i])); err != nil {
				return err
			}
		}
	}
	return nil
}

// ScanPrefixKeysOrdered scans the sorted keys from a position.
func (s *sortedOps) ScanPrefixKeysOrdered(ctx context.Context, prefix, from []byte, reverse bool, cb func(key []byte) (bool, error)) error {
	n := len(s.keys)
	var idx []int
	for i := range n {
		if bytes.HasPrefix([]byte(s.keys[i]), prefix) {
			idx = append(idx, i)
		}
	}
	if reverse {
		slices.Reverse(idx)
	}
	for _, i := range idx {
		if len(from) != 0 {
			c := bytes.Compare([]byte(s.keys[i]), from)
			if (!reverse && c < 0) || (reverse && c > 0) {
				continue
			}
		}
		s.visited++
		more, err := cb([]byte(s.keys[i]))
		if err != nil || !more {
			return err
		}
	}
	return nil
}

// collectOnly hides OrderedOps so the iterator falls back to collecting.
type collectOnly struct{ Ops }

// TestIteratorOrderedMatchesCollecting checks streaming over OrderedOps gives
// the same keys and seeks as the collecting fallback.
func TestIteratorOrderedMatchesCollecting(t *testing.T) {
	// Build the same keys behind an ordered and an unordered Ops.
	ctx := context.Background()
	var keys []string
	for _, p := range []string{"a/", "b/", "c/"} {
		for i := range 20 {
			keys = append(keys, fmt.Sprintf("%s%02d", p, i))
		}
	}
	sort.Strings(keys)
	ordered := &sortedOps{keys: keys}
	unordered := collectOnly{&sortedOps{keys: keys}}

	// Compare full walks and seeks in every direction and prefix.
	for _, prefix := range []string{"", "b/", "b/1", "z/"} {
		for _, reverse := range []bool{false, true} {
			a := NewIterator(ctx, ordered, []byte(prefix), true, reverse)
			b := NewIterator(ctx, unordered, []byte(prefix), true, reverse)
			for step := 0; ; step++ {
				av, bv := a.Next(), b.Next()
				assert.Equal(t, av, bv, "prefix %q reverse=%v step %d", prefix, reverse, step)
				if !av {
					break
				}
				assert.Equal(t, string(a.Key()), string(b.Key()))
			}
			assert.NilError(t, a.Err())
			for _, probe := range []string{"", "a/05", "b/10", "b/99", "c/", "zz", "0"} {
				assert.NilError(t, a.Seek(nilIfEmpty(probe)))
				assert.NilError(t, b.Seek(nilIfEmpty(probe)))
				assert.Equal(t, a.Valid(), b.Valid(), "prefix %q reverse=%v seek %q", prefix, reverse, probe)
				if a.Valid() {
					assert.Equal(t, string(a.Key()), string(b.Key()))
					assert.Equal(t, a.Next(), b.Next())
				}
			}
			a.Close()
			b.Close()
		}
	}
}

// nilIfEmpty returns nil for an empty string, else its bytes.
func nilIfEmpty(s string) []byte {
	if s == "" {
		return nil
	}
	return []byte(s)
}

// TestIteratorOrderedDoesNotCollect checks an iterator over OrderedOps never
// calls the unordered scan that collects every key.
func TestIteratorOrderedDoesNotCollect(t *testing.T) {
	// Iterate a few keys of an ordered store.
	ops := &sortedOps{keys: []string{"a", "b", "c", "d"}}
	it := NewIterator(context.Background(), ops, nil, true, false)
	defer it.Close()
	assert.Assert(t, it.Next())
	assert.Assert(t, it.Next())
	assert.NilError(t, it.Seek([]byte("c")))

	// Verify the unordered collecting scan was never used.
	assert.Equal(t, ops.collected, 0)
	assert.Equal(t, string(it.Key()), "c")
}

// TestPrefixEnd checks the smallest key above a prefix range.
func TestPrefixEnd(t *testing.T) {
	assert.DeepEqual(t, PrefixEnd([]byte("a/")), []byte("a0"))
	assert.DeepEqual(t, PrefixEnd([]byte("a\xff")), []byte("b"))
	assert.Assert(t, PrefixEnd([]byte{0xff, 0xff}) == nil)
	assert.Assert(t, PrefixEnd(nil) == nil)
}
