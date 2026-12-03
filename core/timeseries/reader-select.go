//go:build !goscript

package timeseries

import (
	"context"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
)

// Table reads the object's series table from its series pages.
func (r *Reader) Table(ctx context.Context) (*SeriesTable, error) {
	table := NewSeriesTable()
	err := r.ForEachSeries(ctx, 0, func(_ uint64, set *LabelSet) error {
		table.Add(ToLabels(set))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return table, nil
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
	chunks := make(map[uint64][]Samples, len(matched))
	err := r.ForEachSegment(ctx, mint, maxt, func(seg *Segment) error {
		for _, sc := range seg.GetSeries() {
			if _, ok := matched[sc.GetSeries()]; !ok {
				continue
			}
			for _, c := range sc.GetChunks() {
				if c.GetMaxTime() < mint || c.GetMinTime() > maxt {
					continue
				}
				chunk, _, err := c.Decode()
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
