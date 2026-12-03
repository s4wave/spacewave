//go:build !goscript

package timeseries

import "math"

// Encoding is how a window encodes one series' samples into chunks. The zero
// Encoding keeps every sample exactly in XOR chunks.
type Encoding struct {
	// quantum is the step fitted knot values are rounded to. Zero selects XOR.
	quantum float64
	// door is the swinging door's half-width in quanta.
	door float64
}

// FittedEncoding returns the encoding that stores a series as the knots of a
// polyline within tolerance of every sample, read by linear interpolation
// between knots. A tolerance that is not positive returns the XOR encoding.
//
// The door is half a quantum wide on each side and knots round to whole
// quanta, so a door's half quantum plus a knot's half quantum of rounding
// keep the polyline within one quantum, the tolerance, of each sample.
func FittedEncoding(tolerance float64) Encoding {
	if !(tolerance > 0) {
		return Encoding{}
	}
	return Encoding{quantum: tolerance, door: 0.5}
}

// fitted reports whether e encodes fitted chunks.
func (e Encoding) fitted() bool {
	return e.quantum != 0
}

// maxQuanta bounds a fitted value's magnitude in quanta, so that a knot's
// zigzag delta shifted left by its gap bit fits in a uint64.
const maxQuanta = 1 << 60

// check returns ErrValueRange for a value the encoding cannot store.
func (e Encoding) check(v float64) error {
	if !e.fitted() || math.IsNaN(v) || math.Abs(v/e.quantum) < maxQuanta {
		return nil
	}
	return ErrValueRange
}
