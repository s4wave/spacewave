//go:build !goscript

package timeseries

import (
	"encoding/binary"
	"math"
	"slices"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// A fitted chunk stores the knots of a polyline. Its data is the quantum as a
// little-endian float64, then one knot after another to the end of the data.
// Each knot is two uvarints: the time since the previous knot, or since the
// chunk's MinTime for the first, and a value word. The value word's low bit
// marks a gap knot, which reads as a Prometheus stale marker and carries no
// value. Otherwise the word's other bits are the zigzag delta of the knot's
// value in quanta from the previous valued knot, or from zero for the first.
//
// A reader interpolates linearly between consecutive valued knots and shows
// no value from a gap knot to the next valued knot.

// fittedHeader is the size of a fitted chunk's quantum header.
const fittedHeader = 8

// fitter builds one fitted chunk with the swinging door algorithm.
//
// The door opens at the last placed knot, the anchor, and narrows with each
// sample to the slopes from the anchor that pass within door of every sample
// since. When a sample would close it, the fitter places a knot at the
// previous sample on the middle slope that is still open, rounded to a whole
// quantum, and opens the next door there. Placing the knot on an open slope,
// rather than at the sample's own value, keeps every sample the door covered
// within door of the line.
type fitter struct {
	// enc is the chunk's encoding.
	enc Encoding
	// buf holds the header and the placed knots.
	buf []byte
	// lastT is the time of the last placed knot, or the chunk's first sample
	// time before any.
	lastT int64
	// lastQ is the value in quanta of the last valued knot.
	lastQ int64
	// anchored reports whether a door is open, which is when the last placed
	// knot has a value.
	anchored bool
	// t0 is the anchor's time.
	t0 int64
	// u0 is the anchor's value in quanta.
	u0 float64
	// lo is the lowest slope from the anchor still open.
	lo float64
	// hi is the highest slope from the anchor still open.
	hi float64
	// tp is the time of the door's last sample.
	tp int64
	// n is the number of samples the door covers.
	n int
}

// newFitter constructs a fitter for one chunk in enc whose first sample is at
// minTime.
func newFitter(enc Encoding, minTime int64) *fitter {
	buf := binary.LittleEndian.AppendUint64(make([]byte, 0, 64), math.Float64bits(enc.quantum))
	return &fitter{enc: enc, buf: buf, lastT: minTime}
}

// append adds a sample later than the last. A NaN value places a gap knot.
func (f *fitter) append(t int64, v float64) {
	// End the door at a gap and wait for the next value.
	if math.IsNaN(v) {
		f.close()
		f.place(t, 0, true)
		f.anchored = false
		return
	}

	// Anchor the first value after the start or a gap at its own value.
	u := v / f.enc.quantum
	if !f.anchored {
		q := math.Round(u)
		f.place(t, int64(q), false)
		f.anchored, f.t0, f.u0, f.n = true, t, q, 0
		return
	}

	// Narrow the door to the sample, or place a knot and open a new door at
	// the previous sample when the sample would close it.
	lo, hi := f.slopes(t, u)
	if f.n > 0 && max(f.lo, lo) > min(f.hi, hi) {
		f.close()
		lo, hi = f.slopes(t, u)
	}
	if f.n == 0 {
		f.lo, f.hi = lo, hi
	} else {
		f.lo, f.hi = max(f.lo, lo), min(f.hi, hi)
	}
	f.tp = t
	f.n++
}

// slopes returns the slopes from the anchor to the bottom and top of the
// door at the sample t, u.
func (f *fitter) slopes(t int64, u float64) (float64, float64) {
	dt := float64(t - f.t0)
	return (u - f.enc.door - f.u0) / dt, (u + f.enc.door - f.u0) / dt
}

// end returns the value in quanta of the knot that would end the open door.
func (f *fitter) end() int64 {
	return int64(math.Round(f.u0 + (f.lo+f.hi)/2*float64(f.tp-f.t0)))
}

// close places the knot that ends the open door and anchors the next door
// there. It does nothing when the door covers no sample.
func (f *fitter) close() {
	if !f.anchored || f.n == 0 {
		return
	}
	q := f.end()
	f.place(f.tp, q, false)
	f.t0, f.u0, f.n = f.tp, float64(q), 0
}

// place appends a knot to the chunk.
func (f *fitter) place(t int64, q int64, gap bool) {
	f.buf = f.knot(f.buf, t, q, gap)
	f.lastT = t
	if !gap {
		f.lastQ = q
	}
}

// knot appends to buf the encoding of a knot that follows the last placed
// one.
func (f *fitter) knot(buf []byte, t int64, q int64, gap bool) []byte {
	word := uint64(1)
	if !gap {
		word = zigzag(q-f.lastQ) << 1
	}
	buf = binary.AppendUvarint(buf, uint64(t-f.lastT)) //nolint:gosec // the window orders samples, so the delta is not negative.
	return binary.AppendUvarint(buf, word)
}

// bytes returns the chunk's data, ending the open door at its last sample.
// The fitter is unchanged, so more samples may follow.
func (f *fitter) bytes() []byte {
	out := slices.Clone(f.buf)
	if f.anchored && f.n > 0 {
		out = f.knot(out, f.tp, f.end(), false)
	}
	return out
}

// zigzag maps a signed delta to an unsigned one with small magnitudes small.
func zigzag(d int64) uint64 {
	return uint64(d<<1) ^ uint64(d>>63) //nolint:gosec // zigzag reinterprets the bits.
}

// unzigzag inverts zigzag.
func unzigzag(u uint64) int64 {
	return int64(u>>1) ^ -int64(u&1)
}

// fittedChunk is a decoded fitted chunk.
type fittedChunk struct {
	// minTime is the chunk's MinTime, the first knot's time base.
	minTime int64
	// quantum is the value step.
	quantum float64
	// knots is the knot data after the header.
	knots []byte
}

// decodeFitted reads a fitted chunk's header.
func decodeFitted(c *Chunk) (*fittedChunk, error) {
	// Read the quantum, which must be positive.
	data := c.GetData()
	if len(data) < fittedHeader {
		return nil, errors.Wrap(ErrCorruptStore, "fitted chunk shorter than its header")
	}
	quantum := math.Float64frombits(binary.LittleEndian.Uint64(data))
	if !(quantum > 0) {
		return nil, errors.Wrapf(ErrCorruptStore, "fitted chunk quantum %v", quantum)
	}
	return &fittedChunk{minTime: c.GetMinTime(), quantum: quantum, knots: data[fittedHeader:]}, nil
}

// encoding returns the encoding that re-appends the chunk's knots exactly:
// its quantum and a closed door, so a merge never moves a knot.
func (c *fittedChunk) encoding() Encoding {
	return Encoding{quantum: c.quantum}
}

// Iterator returns an iterator over the chunk's knots, reusing it when it is
// a fitted iterator.
func (c *fittedChunk) Iterator(it chunkenc.Iterator) chunkenc.Iterator {
	fit, ok := it.(*fittedIterator)
	if !ok {
		fit = &fittedIterator{}
	}
	*fit = fittedIterator{chunk: c, t: c.minTime}
	return fit
}

// fittedIterator reads a fitted chunk's knots as float samples. It decodes
// each knot as Next reaches it.
type fittedIterator struct {
	// chunk is the chunk being read.
	chunk *fittedChunk
	// pos is the offset of the next knot in chunk.knots.
	pos int
	// t is the current knot's time.
	t int64
	// q is the value in quanta of the latest valued knot.
	q int64
	// v is the current knot's value.
	v float64
	// done reports that the knots ran out or failed.
	done bool
	// err is the decode failure.
	err error
}

// Next advances to the next knot.
func (it *fittedIterator) Next() chunkenc.ValueType {
	// Stop at the end of the data.
	if it.done || it.pos >= len(it.chunk.knots) {
		it.done = true
		return chunkenc.ValNone
	}

	// Read the knot's time delta and value word.
	dt, n := binary.Uvarint(it.chunk.knots[it.pos:])
	if n <= 0 || dt > math.MaxInt64 {
		return it.fail("knot time")
	}
	it.pos += n
	word, n := binary.Uvarint(it.chunk.knots[it.pos:])
	if n <= 0 {
		return it.fail("knot value")
	}
	it.pos += n

	// Apply them to the running time and value.
	it.t += int64(dt) //nolint:gosec // Next rejects a delta above MaxInt64.
	if word&1 != 0 {
		it.v = math.Float64frombits(value.StaleNaN)
	} else {
		it.q += unzigzag(word >> 1)
		it.v = float64(it.q) * it.chunk.quantum
	}
	return chunkenc.ValFloat
}

// fail ends the iterator with a corrupt-store error naming what failed.
func (it *fittedIterator) fail(what string) chunkenc.ValueType {
	it.done = true
	it.err = errors.Wrapf(ErrCorruptStore, "fitted chunk: bad %s", what)
	return chunkenc.ValNone
}

// Seek advances to the first knot at or after t. It stays on the current
// knot when that knot is already at or after t.
func (it *fittedIterator) Seek(t int64) chunkenc.ValueType {
	if it.done {
		return chunkenc.ValNone
	}
	if it.pos > 0 && it.t >= t {
		return chunkenc.ValFloat
	}
	for {
		vt := it.Next()
		if vt == chunkenc.ValNone || it.t >= t {
			return vt
		}
	}
}

// At returns the current knot's time and value.
func (it *fittedIterator) At() (int64, float64) {
	return it.t, it.v
}

// AtHistogram returns no histogram: fitted chunks hold floats.
func (it *fittedIterator) AtHistogram(*histogram.Histogram) (int64, *histogram.Histogram) {
	return it.t, nil
}

// AtFloatHistogram returns no histogram: fitted chunks hold floats.
func (it *fittedIterator) AtFloatHistogram(*histogram.FloatHistogram) (int64, *histogram.FloatHistogram) {
	return it.t, nil
}

// AtT returns the current knot's time.
func (it *fittedIterator) AtT() int64 {
	return it.t
}

// AtST returns no start time: fitted chunks do not record one.
func (it *fittedIterator) AtST() int64 {
	return 0
}

// Err returns the decode failure.
func (it *fittedIterator) Err() error {
	return it.err
}

// _ is a type assertion
var _ chunkenc.Iterator = (*fittedIterator)(nil)
