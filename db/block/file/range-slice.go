package file

import (
	"math"
	"sort"
)

// RangeSlice is a file's ranges, ordered by start and then nonce.
type RangeSlice []*Range

// LocatePosition locates the range covering a position pos.
// returns the index of that range
// returns nil, 0, false if no range covering pos is located.
func (r RangeSlice) LocatePosition(pos int) (*Range, int, bool) {
	// Skip range lookup when the file has no ranges.
	rlen := len(r)
	if rlen == 0 {
		return nil, 0, false
	}

	// find lowest index where start > pos
	// if not found, returns n
	idxAfter := sort.Search(rlen, func(i int) bool {
		if r[i].GetStart() > math.MaxInt {
			return true
		}
		return int(r[i].GetStart()) > pos //nolint:gosec
	})

	// Select the newest range covering the requested file position.
	foundNonce, foundIdx := -1, -1
	for i := idxAfter - 1; i >= 0; i-- {
		rng := r[i]
		if rng.GetStart() > math.MaxInt || rng.GetLength() > math.MaxInt {
			continue
		}
		rStart := int(rng.GetStart())         //nolint:gosec
		rEnd := rStart + int(rng.GetLength()) //nolint:gosec
		if pos < rStart || pos >= rEnd {
			continue
		}
		rNonce := int(rng.GetNonce()) //nolint:gosec
		if rNonce < foundNonce {
			continue
		}
		foundNonce = rNonce
		foundIdx = i
	}
	if foundNonce == -1 {
		return nil, 0, false
	}
	return r[foundIdx], foundIdx, true
}
