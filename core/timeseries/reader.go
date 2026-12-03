package timeseries

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// Reader reads one object's segment store: its series table and segments.
// It holds no state beyond the transaction, which the caller discards.
//
// The reads here use only the stored form, so they build without the
// Prometheus packages, as in a GoScript build. Reads that build Prometheus
// label sets and chunks are in reader-select.go.
type Reader struct {
	// kv is the transaction over the object's key-value tree.
	kv kvtx.Tx
}

// NewReader constructs a reader over a transaction on an object's tree.
func NewReader(kv kvtx.Tx) *Reader {
	return &Reader{kv: kv}
}

// ForEachSeries calls fn with each series numbered from and above and its
// stored label set, in series number order.
func (r *Reader) ForEachSeries(ctx context.Context, from uint64, fn func(num uint64, set *LabelSet) error) error {
	// Number each page's series from its first, which follows the last page.
	var num uint64
	it := r.kv.Iterate(ctx, []byte{pageKeyPrefix}, true, false)
	defer it.Close()
	for it.Next() {
		first, err := parsePageKey(it.Key())
		if err != nil {
			return err
		}
		if first != num {
			return errors.Wrapf(ErrCorruptStore, "series page starts at %d, want %d", first, num)
		}
		data, err := it.Value()
		if err != nil {
			return err
		}
		page := &SeriesPage{}
		if err := page.UnmarshalVT(data); err != nil {
			return errors.Wrap(err, "decode series page")
		}

		// Hand each series from from to the caller.
		for _, set := range page.GetSeries() {
			if num >= from {
				if err := fn(num, set); err != nil {
					return err
				}
			}
			num++
		}
	}
	return it.Err()
}

// LastSegmentMaxTime returns the latest sample time the object has committed.
// It returns false when the object has no segment.
func (r *Reader) LastSegmentMaxTime(ctx context.Context) (int64, bool, error) {
	// Segment keys sort by time, so the last key holds the latest time.
	it := r.kv.Iterate(ctx, []byte{segmentKeyPrefix}, true, true)
	defer it.Close()
	if !it.Next() {
		return 0, false, it.Err()
	}
	_, maxTime, err := parseSegmentKey(it.Key())
	return maxTime, err == nil, err
}

// ForEachSegment calls fn with each segment overlapping mint to maxt
// inclusive, in time order. Segment keys carry the time range, so a segment
// outside the range is not read.
func (r *Reader) ForEachSegment(ctx context.Context, mint, maxt int64, fn func(*Segment) error) error {
	it := r.kv.Iterate(ctx, []byte{segmentKeyPrefix}, true, false)
	defer it.Close()
	for it.Next() {
		// Skip a segment before the range and stop after the last one in it.
		segMin, segMax, err := parseSegmentKey(it.Key())
		if err != nil {
			return err
		}
		if segMin > maxt {
			break
		}
		if segMax < mint {
			continue
		}

		// Decode the segment and hand it to the caller.
		data, err := it.Value()
		if err != nil {
			return err
		}
		seg := &Segment{}
		if err := seg.UnmarshalVT(data); err != nil {
			return errors.Wrap(err, "decode segment")
		}
		if err := fn(seg); err != nil {
			return err
		}
	}
	return it.Err()
}
