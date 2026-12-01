package sobject_stateindex

import "github.com/pkg/errors"

// Range assembles one piece from byte ranges that arrive in order. The first
// range states the piece's total size, and every later range must state the
// same size and start where the previous one ended, so a duplicated,
// overlapping or reordered range is refused rather than merged. A Range does
// not check the assembled bytes; Walk.Add checks them against the piece's
// hash. The zero value is ready to use. A Range is not safe for concurrent
// use.
type Range struct {
	// started reports whether the first range arrived.
	started bool
	// total is the piece's size, stated by the first range.
	total uint64
	// data holds the bytes received so far.
	data []byte
}

// Next returns the offset of the next byte the Range lacks.
func (r *Range) Next() uint64 {
	return uint64(len(r.data))
}

// Total returns the piece's size, or zero before the first range.
func (r *Range) Total() uint64 {
	return r.total
}

// Add appends data, the bytes at offset of a piece of total bytes, and
// reports whether the piece is complete. The first range must start at zero
// and state a total of at most limit, which bounds what one piece may make
// the receiver hold. It returns ErrMalformed and leaves the Range unchanged
// for a range that does not continue the piece.
func (r *Range) Add(offset, total uint64, data []byte, limit uint64) (bool, error) {
	// Bound the piece by its first range, and hold later ranges to it.
	if !r.started && total > limit {
		return false, errors.Wrapf(ErrMalformed, "piece of %d bytes exceeds %d", total, limit)
	}
	if r.started && total != r.total {
		return false, errors.Wrap(ErrMalformed, "piece changed its size")
	}

	// Require the next range: no gap, overlap or duplicate, and progress
	// until the piece is complete.
	if offset != r.Next() || uint64(len(data)) > total-offset || (len(data) == 0 && offset != total) {
		return false, errors.Wrap(ErrMalformed, "range does not continue its piece")
	}

	// Append it, reserving the whole piece on the first range.
	if !r.started {
		r.started, r.total, r.data = true, total, make([]byte, 0, total)
	}
	r.data = append(r.data, data...)
	return r.Next() == r.total, nil
}

// Bytes returns the bytes received so far, the whole piece once Add reported
// it complete. The caller owns them; the Range must not be used afterward.
func (r *Range) Bytes() []byte {
	return r.data
}
