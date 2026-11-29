package promstorage

import (
	"context"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/kvtx"
	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
)

// StoreReader reads one target's key-value tree: its labels and, through the
// timeseries reader, its series and samples. It holds no state beyond the
// transaction, which the caller discards.
type StoreReader struct {
	// kv is the transaction over the target's key-value tree.
	kv kvtx.Tx
	// ts reads the target's timeseries store.
	ts *timeseries.Reader
}

// NewStoreReader constructs a reader over a transaction on a target's tree.
func NewStoreReader(kv kvtx.Tx) *StoreReader {
	return &StoreReader{kv: kv, ts: timeseries.NewReader(kv)}
}

// Meta returns the target's TargetMeta.
func (r *StoreReader) Meta(ctx context.Context) (*s4wave_prom.TargetMeta, error) {
	// Read and decode the target's TargetMeta.
	data, found, err := r.kv.Get(ctx, s4wave_prom.MetaKey())
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.Wrap(timeseries.ErrCorruptStore, "missing target meta")
	}
	meta := &s4wave_prom.TargetMeta{}
	if err := meta.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "decode target meta")
	}
	return meta, nil
}

// TargetLabels returns the labels every series of the target carries.
func (r *StoreReader) TargetLabels(ctx context.Context) (labels.Labels, error) {
	meta, err := r.Meta(ctx)
	if err != nil {
		return labels.EmptyLabels(), err
	}
	return ToLabels(meta.GetLabels()), nil
}

// Select returns the target's series matching matchers, with their samples in
// mint to maxt. The target's labels are added to every series. The series are
// not sorted.
func (r *StoreReader) Select(ctx context.Context, mint, maxt int64, matchers []*labels.Matcher) ([]storage.Series, error) {
	// Match the series, then read their samples in the range.
	matched, err := r.match(ctx, matchers)
	if err != nil {
		return nil, err
	}
	return r.ts.Select(ctx, mint, maxt, matched)
}

// Labels returns the full label sets of the target's series matching
// matchers, ignoring time.
func (r *StoreReader) Labels(ctx context.Context, matchers []*labels.Matcher) ([]labels.Labels, error) {
	// Match the series and return their label sets.
	matched, err := r.match(ctx, matchers)
	if err != nil {
		return nil, err
	}
	out := make([]labels.Labels, 0, len(matched))
	for _, lset := range matched {
		out = append(out, lset)
	}
	return out, nil
}

// match returns the full label sets of the target's series matching all
// matchers, by series number. A matcher on a name the target sets decides for
// every series of the target, so a target it rules out has its series table
// left unread.
func (r *StoreReader) match(ctx context.Context, matchers []*labels.Matcher) (map[uint64]labels.Labels, error) {
	// Rule out the whole target on a matcher of its own labels.
	meta, err := r.TargetLabels(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range matchers {
		if meta.Has(m.Name) && !m.Matches(meta.Get(m.Name)) {
			return nil, nil
		}
	}

	// Match the series table.
	table, err := r.ts.Table(ctx)
	if err != nil {
		return nil, err
	}
	return timeseries.MatchSeries(meta, table, matchers), nil
}
