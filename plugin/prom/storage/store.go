// Package promstorage stores and queries committed Prometheus samples.
package promstorage

import (
	"context"
	"math"
	"time"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/s4wave/spacewave/core/timeseries"
	"github.com/s4wave/spacewave/db/block"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
)

// Store is the single writer of one target's samples.
//
// The target is a World object whose root is a block-backed key-value tree
// holding its TargetMeta, its TargetStatus and a timeseries store of its
// samples. Store adds the target's rules to the timeseries store: every
// series carries the target's labels, a sample may not set one of them, the
// TargetMeta sets the retention, and the TargetStatus marks the writer.
type Store struct {
	// meta holds the labels that every series of the target carries.
	meta labels.Labels
	// ts writes the target's samples.
	ts *timeseries.Store
}

// CreateStore creates the World object key as an empty target carrying the
// labels target on every series, and returns its writer.
func CreateStore(ctx context.Context, eng world.Engine, key string, target labels.Labels) (*Store, error) {
	meta := &s4wave_prom.TargetMeta{Labels: NewLabelSet(target)}
	err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, wtx world.WorldState) error {
		return s4wave_prom.CreateTarget(ctx, wtx, key, meta)
	})
	if err != nil {
		return nil, err
	}
	return &Store{meta: target, ts: timeseries.NewStore(key, storeConfig(meta))}, nil
}

// OpenStore opens the existing target key for writing, reading its labels,
// series table, latest committed time and status.
func OpenStore(ctx context.Context, eng world.Engine, key string) (*Store, error) {
	var st *Store
	err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, wtx world.WorldState) error {
		// Access the target's tree.
		obj, err := world.MustGetObject(ctx, wtx, key)
		if err != nil {
			return err
		}
		defer world.ReleaseObjectState(obj)
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			// Open the tree for reading.
			kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, false)
			if err != nil {
				return err
			}
			defer kv.Discard()

			// Read the meta, then resume the writer after the committed state.
			r := NewStoreReader(kv)
			meta, err := r.Meta(ctx)
			if err != nil {
				return err
			}
			ts, err := timeseries.ResumeStore(ctx, r.ts, key, storeConfig(meta))
			if err != nil {
				return err
			}
			st = &Store{meta: ToLabels(meta.GetLabels()), ts: ts}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, errors.Wrapf(err, "open target %q", key)
	}
	return st, nil
}

// storeConfig is how a target with meta keeps its samples.
func storeConfig(meta *s4wave_prom.TargetMeta) timeseries.Config {
	return timeseries.Config{Retention: meta.Retention(), StatusKey: s4wave_prom.StatusKey()}
}

// Key returns the World object key of the target.
func (s *Store) Key() string {
	return s.ts.Key()
}

// WaitScrape waits for the next scrape tick, cancellation, or loss of the
// writer, as timeseries.Store.WaitTick describes.
func (s *Store) WaitScrape(ctx context.Context, tick <-chan time.Time) error {
	return s.ts.WaitTick(ctx, tick)
}

// Append adds a sample of the series lset to the open window.
//
// lset must not carry a name that the target's labels set, or Append returns
// ErrReservedLabel. The ordering rules are timeseries.Store.Append's.
func (s *Store) Append(lset labels.Labels, t int64, v float64) error {
	var reserved error
	lset.Range(func(l labels.Label) {
		if s.meta.Has(l.Name) {
			reserved = errors.Wrapf(ErrReservedLabel, "%q", l.Name)
		}
	})
	if reserved != nil {
		return reserved
	}
	return s.ts.Append(lset, t, v)
}

// AppendStale adds a stale marker for the series lset at time t, which tells
// PromQL the series ended, as Prometheus does for a failed or vanished scrape.
func (s *Store) AppendStale(lset labels.Labels, t int64) error {
	return s.Append(lset, t, math.Float64frombits(value.StaleNaN))
}

// SetStatus records status to commit with the next window that holds samples.
// A later call replaces an uncommitted status.
func (s *Store) SetStatus(status *s4wave_prom.TargetStatus) error {
	data, err := status.MarshalVT()
	if err != nil {
		return err
	}
	s.ts.SetStatus(data)
	return nil
}

// Rollback discards every uncommitted sample and the series only they
// introduced. It returns timeseries.ErrCommitInProgress while a commit is
// running.
func (s *Store) Rollback() error {
	return s.ts.Rollback()
}

// CommitStores writes each store's open window as one segment in one World
// transaction, as timeseries.CommitStores describes.
func CommitStores(ctx context.Context, eng world.Engine, stores ...*Store) (timeseries.CommitStats, error) {
	ts := make([]*timeseries.Store, len(stores))
	for i, s := range stores {
		ts[i] = s.ts
	}
	return timeseries.CommitStores(ctx, eng, ts...)
}

// ExportLabels renames each label of lset that the target also sets to
// exported_<name>, as Prometheus does without honor_labels.
func (s *Store) ExportLabels(lset labels.Labels) labels.Labels {
	// Keep the set when no name clashes.
	meta := s.meta
	clash := false
	lset.Range(func(l labels.Label) { clash = clash || meta.Has(l.Name) })
	if !clash {
		return lset
	}

	// Rebuild it with the clashing names prefixed.
	b := labels.NewScratchBuilder(lset.Len())
	lset.Range(func(l labels.Label) {
		name := l.Name
		if meta.Has(name) {
			name = "exported_" + name
		}
		b.Add(name, l.Value)
	})
	b.Sort()
	return b.Labels()
}
