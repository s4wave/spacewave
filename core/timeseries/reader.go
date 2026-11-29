package timeseries

import (
	"context"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/s4wave/spacewave/db/kvtx"
)

// Reader reads one object's segment store: its series table and segments.
// It holds no state beyond the transaction, which the caller discards.
type Reader struct {
	// kv is the transaction over the object's key-value tree.
	kv kvtx.Tx
}

// NewReader constructs a reader over a transaction on an object's tree.
func NewReader(kv kvtx.Tx) *Reader {
	return &Reader{kv: kv}
}

// Table reads the object's series table from its series pages.
func (r *Reader) Table(ctx context.Context) (*SeriesTable, error) {
	// Append each page's series in key order, which is series number order.
	table := NewSeriesTable()
	it := r.kv.Iterate(ctx, []byte{pageKeyPrefix}, true, false)
	defer it.Close()
	for it.Next() {
		first, err := parsePageKey(it.Key())
		if err != nil {
			return nil, err
		}
		if first != table.Len() {
			return nil, errors.Wrapf(ErrCorruptStore, "series page starts at %d, want %d", first, table.Len())
		}
		data, err := it.Value()
		if err != nil {
			return nil, err
		}
		page := &SeriesPage{}
		if err := page.UnmarshalVT(data); err != nil {
			return nil, errors.Wrap(err, "decode series page")
		}
		for _, set := range page.GetSeries() {
			table.Add(ToLabels(set))
		}
	}
	return table, it.Err()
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

// Select returns the series in matched, keyed by series number, that have
// samples in mint to maxt, each with its label set from matched. The series
// are not sorted.
func (r *Reader) Select(ctx context.Context, mint, maxt int64, matched map[uint64]labels.Labels) ([]storage.Series, error) {
	// Read nothing when no series matched.
	if len(matched) == 0 {
		return nil, nil
	}

	// Collect the matched series' chunks that overlap the range.
	chunks := make(map[uint64][]chunkenc.Chunk, len(matched))
	err := r.ForEachSegment(ctx, mint, maxt, func(seg *Segment) error {
		for _, sc := range seg.GetSeries() {
			if _, ok := matched[sc.GetSeries()]; !ok {
				continue
			}
			for _, c := range sc.GetChunks() {
				if c.GetMaxTime() < mint || c.GetMinTime() > maxt {
					continue
				}
				chunk, err := c.Decode()
				if err != nil {
					return err
				}
				chunks[sc.GetSeries()] = append(chunks[sc.GetSeries()], chunk)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Build one series per matched number that has samples in the range.
	out := make([]storage.Series, 0, len(chunks))
	for num, parts := range chunks {
		out = append(out, newChunkSeries(matched[num], parts))
	}
	return out, nil
}

// MatchSeries returns the full label sets, base included, of the series in
// table matching all matchers, by series number. base is the label set every
// series of the object carries.
func MatchSeries(base labels.Labels, table *SeriesTable, matchers []*labels.Matcher) map[uint64]labels.Labels {
	out := make(map[uint64]labels.Labels)
	for num := range table.Len() {
		full := MergeLabels(base, table.Labels(num))
		match := true
		for _, m := range matchers {
			if !m.Matches(full.Get(m.Name)) {
				match = false
				break
			}
		}
		if match {
			out[num] = full
		}
	}
	return out
}
