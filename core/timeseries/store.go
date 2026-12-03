//go:build !goscript

// Package timeseries stores sample series in a World object's key-value tree.
//
// A store keeps a table of series label sets and immutable segments of
// chunk-encoded samples, written one commit window at a time. It owns the
// keys under its two prefixes; the object's owner, such as a Prometheus
// target or a pose recorder, keeps its own keys beside them.
package timeseries

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/s4wave/spacewave/db/block"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
)

// Store is the single writer of one object's samples.
//
// The Store keeps the open window and the object's series table in memory.
// Append adds to the window and CommitStores writes the window as one segment.
// A crash or Rollback loses only the uncommitted window. Exactly one Store
// writes an object, so a Store reads the tree after it opens only to maintain
// its segments and to check that it is still the writer: the commit that
// closes a CompactSpan bucket drops expired segments and merges the closed
// buckets' segments in the same transaction, and a commit that finds a status
// this Store did not write stands the Store down instead of writing.
type Store struct {
	// key is the World object key.
	key string
	// conf is how the store keeps samples.
	conf Config

	// mtx guards the fields below.
	mtx sync.Mutex
	// table maps series label sets to series numbers, including series that
	// only the uncommitted windows introduced.
	table *SeriesTable
	// open is the window Append adds to.
	open *Window
	// frozen is the encoded window a commit is writing, or retrying after a
	// failed commit, and is nil when none is pending.
	frozen *commitBatch
	// inFlight is set while a commit of the frozen batch is running.
	inFlight bool
	// committedSeries is the number of series the committed pages hold.
	committedSeries uint64
	// committedMax is the latest sample time committed, valid when hasCommitted.
	committedMax int64
	// hasCommitted is set once the object holds a segment.
	hasCommitted bool
	// status is the status the next window commits, or nil.
	status []byte
	// seen is the status the object held when this Store last opened or
	// wrote it, or nil if it held none.
	seen []byte
	// lost is closed when a commit stands the Store down.
	lost chan struct{}
	// isLost is set once lost is closed.
	isLost bool
}

// NewStore returns the writer of key, an object that holds no samples or
// status yet.
func NewStore(key string, conf Config) *Store {
	return newStore(key, conf, NewSeriesTable(), false, 0, nil)
}

// ResumeStore returns the writer of key, whose tree r reads, continuing after
// its committed series table, latest sample and status.
func ResumeStore(ctx context.Context, r *Reader, key string, conf Config) (*Store, error) {
	// Read the committed table, latest sample time and status.
	table, err := r.Table(ctx)
	if err != nil {
		return nil, err
	}
	maxTime, has, err := r.LastSegmentMaxTime(ctx)
	if err != nil {
		return nil, err
	}
	seen, _, err := r.kv.Get(ctx, conf.StatusKey)
	if err != nil {
		return nil, err
	}
	return newStore(key, conf, table, has, maxTime, seen), nil
}

// newStore constructs a store over the committed table, latest sample time
// and status seen.
func newStore(key string, conf Config, table *SeriesTable, hasCommitted bool, committedMax int64, seen []byte) *Store {
	return &Store{
		key:             key,
		conf:            conf,
		table:           table,
		open:            NewWindow(table.Len()),
		committedSeries: table.Len(),
		committedMax:    committedMax,
		hasCommitted:    hasCommitted,
		seen:            seen,
		lost:            make(chan struct{}),
	}
}

// Key returns the World object key.
func (s *Store) Key() string {
	return s.key
}

// WaitTick waits for tick, cancellation, or loss of the writer. A commit that
// finds another writer changed the object's status since this Store opened it
// stands the Store down, and WaitTick then returns ErrStoodDown; the writer
// must reopen the object before writing again.
func (s *Store) WaitTick(ctx context.Context, tick <-chan time.Time) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.lost:
		return ErrStoodDown
	case <-tick:
		return nil
	}
}

// Append adds a sample of the series lset to the open window.
//
// The timestamp must be later than every sample the object has committed or
// is committing, and later than the series' earlier samples in the open
// window. Otherwise Append returns storage.ErrOutOfOrderSample, or
// storage.ErrDuplicateSampleForTimestamp for the same time with another value.
func (s *Store) Append(lset labels.Labels, t int64, v float64) error {
	// Keep each window after the one before it, so segments never overlap.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if floor, ok := s.floorLocked(); ok && t <= floor {
		return storage.ErrOutOfOrderSample
	}

	// Number the series if the window is the first to see it, then append.
	num, ok := s.table.Lookup(lset)
	if !ok {
		num = s.table.Add(lset.Copy())
	}
	var enc Encoding
	if s.conf.Encoding != nil {
		enc = s.conf.Encoding(lset)
	}
	return s.open.Append(num, enc, t, v)
}

// SetStatus records the encoded status to commit with the next window that
// holds samples. A later call replaces an uncommitted status.
func (s *Store) SetStatus(status []byte) {
	s.mtx.Lock()
	s.status = status
	s.mtx.Unlock()
}

// Rollback discards every uncommitted sample and the series only they
// introduced. It returns ErrCommitInProgress while a commit is running.
func (s *Store) Rollback() error {
	// Refuse while a commit is running.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.inFlight {
		return ErrCommitInProgress
	}

	// Forget the frozen batch, the open window and the series they introduced.
	s.frozen = nil
	s.table.Truncate(s.committedSeries)
	s.open = NewWindow(s.committedSeries)
	return nil
}

// floorLocked returns the latest sample time that is committed or frozen.
// Callers hold mtx.
func (s *Store) floorLocked() (int64, bool) {
	floor, ok := s.committedMax, s.hasCommitted
	if s.frozen != nil && (!ok || s.frozen.maxTime > floor) {
		floor, ok = s.frozen.maxTime, true
	}
	return floor, ok
}

// freeze returns the batch a commit should write: the batch left by a failed
// commit, or else the open window encoded as a batch. It returns nil when
// there is nothing to write. A returned batch is in flight until finish.
func (s *Store) freeze() (*commitBatch, error) {
	// Refuse while a commit is running.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.inFlight {
		return nil, ErrCommitInProgress
	}

	// Encode the open window with the pending status, unless a failed commit
	// left a batch to retry.
	if s.frozen == nil {
		batch, err := newCommitBatch(s.open, s.table)
		if err != nil || batch == nil {
			return nil, err
		}
		batch.expect = s.seen
		if s.status != nil {
			batch.entries = append(batch.entries, batchEntry{key: s.conf.StatusKey, value: s.status})
			batch.status = s.status
			s.status = nil
		}
		batch.maintain = s.hasCommitted && CompactBucket(batch.maxTime+1) > CompactBucket(s.committedMax+1)
		s.frozen = batch
		s.open = NewWindow(s.table.Len())
	}

	// Mark the commit running and hand out the batch.
	s.inFlight = true
	return s.frozen, nil
}

// finish ends the in-flight commit of batch. A written batch becomes
// committed state. A failed batch stays frozen for the next commit.
func (s *Store) finish(batch *commitBatch, written bool) {
	// End the commit. A failed commit leaves the frozen batch for the
	// next try.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.inFlight = false
	if !written {
		return
	}

	// Move the committed state past the written batch.
	s.frozen = nil
	s.committedSeries = batch.endSeries
	s.committedMax, s.hasCommitted = batch.maxTime, true
	if batch.status != nil {
		s.seen = batch.status
	}
}

// standDown ends the in-flight commit without writing it and wakes WaitTick.
func (s *Store) standDown() {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.inFlight = false
	if !s.isLost {
		s.isLost = true
		close(s.lost)
	}
}

// write stores batch in the object's tree within wtx. Writing a batch again
// stores the same keys with the same values, so a replayed or retried commit
// is harmless. It returns ErrStoodDown, writing nothing, when the object's
// status is not the one the Store last saw.
func (s *Store) write(ctx context.Context, wtx world.WorldState, batch *commitBatch) error {
	// Open the object. It must exist because its owner created it before
	// opening a Store on it.
	obj, err := world.MustGetObject(ctx, wtx, s.key)
	if err != nil {
		return errors.Wrapf(err, "object %q", s.key)
	}
	defer world.ReleaseObjectState(obj)

	// Set the batch's keys in the object's tree and move the object root.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		// Open the tree for writing.
		kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, true)
		if err != nil {
			return err
		}
		defer kv.Discard()

		// Stand down when another writer has written the status since.
		status, _, err := kv.Get(ctx, s.conf.StatusKey)
		if err != nil {
			return err
		}
		if !bytes.Equal(status, batch.expect) {
			return ErrStoodDown
		}

		// Set every entry and maintain the segments when the batch opens a
		// bucket, then commit the tree to move the object root.
		for _, e := range batch.entries {
			if err := kv.Set(ctx, e.key, e.value); err != nil {
				return err
			}
		}
		if batch.maintain {
			if err := maintain(ctx, kv, batch.maxTime, s.conf.Retention); err != nil {
				return errors.Wrap(err, "maintain segments")
			}
		}
		return kv.Commit(ctx)
	})
	return err
}
