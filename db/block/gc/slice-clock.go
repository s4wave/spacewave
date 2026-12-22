package block_gc

import (
	"bytes"
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// DefaultSliceBudget is how long a timed upkeep slice's own work holds the
// store's writer at most: an adoption slice or one list rebuild transaction
// checks its sliceClock after every step and ends at the first check past
// the budget, so a waiting writer waits for at most the budget, one step and
// the commit. Commits measured up to about 80 ms on a large s4db store, so
// the budget keeps a slice's hold under 100 ms while each slice still does
// enough work that commits do not dominate an adoption's wall time. It stays
// under the 25 ms a warm attempt's body may take for
// kvtx.RunBackgroundTransaction to hold the writer for the next, and half
// the 50 ms that held attempt's body may run, so a warm slice qualifies for
// that hold and finishes inside it.
const DefaultSliceBudget = 20 * time.Millisecond

// UpkeepSlices is implemented by a Store that chooses how its upkeep slices
// are bounded: the adoption's slices and the list rebuild's transactions.
// A Store without it takes DefaultSliceBudget.
type UpkeepSlices interface {
	// UpkeepSliceBudget returns how long each upkeep slice's own work may
	// hold the writer. Zero bounds each slice by records alone, as before
	// the time cap: an adoption slice reads up to sliceRecords records of
	// each kind, stepping over every deleted key before them in one seek,
	// and a rebuild writes each batch in one transaction.
	UpkeepSliceBudget() time.Duration
}

// upkeepBudget returns the slice budget store chooses, as UpkeepSlices
// describes.
func upkeepBudget(store Store) time.Duration {
	if s, ok := store.(UpkeepSlices); ok {
		return s.UpkeepSliceBudget()
	}
	return DefaultSliceBudget
}

// UpkeepUpdater is implemented by a Store that can run an upkeep slice's
// transaction without holding its writer while the slice reads: the
// adoption's count slices, the list rebuild's transactions, ProveFront's
// writes among them, and the collector's run build, root seeding and down log
// seeding, as Collector.upkeep describes. A Store without it runs them through
// Update.
type UpkeepUpdater interface {
	// UpdateUpkeep runs fn as Update does, in a transaction the store may
	// open on a snapshot without its writer, taking the writer only to
	// commit: there it refuses the commit when a commit after the snapshot
	// changed a record fn read, and runs fn again on a fresh transaction. So
	// fn's reads, cold or not, delay no writer, and the writer waits behind
	// only the commit. After a few conflicts, behind a run short enough to
	// show its pages warm, a store that bounds reads runs fn once holding the
	// writer, so a slice that reads what every commit writes still finishes,
	// holding the writer for one run whose reads fail past 50 ms, as
	// kvtx.RunBackgroundTransaction describes. It may run fn several times,
	// as Update may, and only the run it commits counts.
	UpdateUpkeep(ctx context.Context, fn func(rec *Records, blocks block.StoreOps) error) error
}

// updateUpkeep runs fn in one transaction of store as UpkeepUpdater
// describes, or through Update when store does not implement it.
func updateUpkeep(ctx context.Context, store Store, fn func(rec *Records, blocks block.StoreOps) error) error {
	if s, ok := store.(UpkeepUpdater); ok {
		return s.UpdateUpkeep(ctx, fn)
	}
	return store.Update(ctx, fn)
}

// sliceClock is the time cap of one run of an upkeep slice's transaction
// function. The slice checks spent after each step, a key it visits or a
// record it handles, and ends at the first check past the deadline, so it
// always takes at least one step. Each run of the function starts its own
// clock, since a store may run it again. The zero value never expires: a
// slice bounded by records alone.
type sliceClock struct {
	// deadline is when the slice ends, or zero for none.
	deadline time.Time
}

// startClock starts a clock that expires budget from now, or one that never
// does for a zero budget.
func startClock(budget time.Duration) sliceClock {
	if budget <= 0 {
		return sliceClock{}
	}
	return sliceClock{deadline: time.Now().Add(budget)}
}

// spent reports whether the slice reached its deadline.
func (c sliceClock) spent() bool {
	return !c.deadline.IsZero() && !time.Now().Before(c.deadline)
}

// scanKinds reads, in one key order, the records of each of kinds whose key,
// after the prefix and kind, sorts after after, nil for the first. It steps
// one iterator per kind in lockstep: each step visits the smallest key any
// of them stands on, in every kind that has it, and a deleted key is a step
// too where the store shows deleted keys (kvtx.DeletedIterator), so a run of
// tombstones costs steps the clock counts rather than one unbounded seek. It
// stops after the step at which clk is spent or a kind holds limit records,
// and returns each kind's records, in kinds' order, with the key of that last
// step: the bound, through which it read every kind. A nil bound means it
// read every kind to its end. It takes at least one step, so the bound sorts
// after after, and it reads everything before returning, so the caller may
// write in the same transaction.
//
// Cost: per step one iterator advance per kind on the step's key, with the
// run blocks those advances load, and a value copy per live record.
func (r *Records) scanKinds(ctx context.Context, after []byte, limit int, clk sliceClock, kinds ...byte) ([]sortedRecords, []byte, error) {
	// Seek each kind's iterator past after, and past the kind's bare key
	// when after is nil: no scanned kind keeps a record there, but a clear
	// leaves its tombstone, and a bound on it would be the empty key, which
	// the cursor cannot tell from nil, so the next slice would scan it again.
	from := append(bytes.Clone(after), 0)
	its := make([]kvtx.Iterator, len(kinds))
	prefixes := make([][]byte, len(kinds))
	defer func() {
		for _, it := range its {
			if it != nil {
				it.Close()
			}
		}
	}()
	for i, kind := range kinds {
		prefixes[i] = r.key(kind)
		its[i] = r.tx.Iterate(ctx, prefixes[i], true, false)
		kvtx.ShowDeleted(its[i])
		if err := its[i].Seek(append(bytes.Clone(prefixes[i]), from...)); err != nil {
			return nil, nil, err
		}
	}

	// Step the smallest key until the clock or a kind's limit stops the scan.
	out := make([]sortedRecords, len(kinds))
	for {
		// Find the step's key, the smallest any iterator stands on.
		var key []byte
		var found bool
		for i, it := range its {
			if !it.Valid() {
				if err := it.Err(); err != nil {
					return nil, nil, err
				}
				continue
			}
			k := it.Key()[len(prefixes[i]):]
			if !found || bytes.Compare(k, key) < 0 {
				key, found = k, true
			}
		}
		if !found {
			return out, nil, nil
		}
		key = bytes.Clone(key)

		// Visit it in every kind that has it, copying the live records.
		var full bool
		for i, it := range its {
			if !it.Valid() || !bytes.Equal(it.Key()[len(prefixes[i]):], key) {
				continue
			}
			if !kvtx.Deleted(it) {
				v, err := it.Value()
				if err != nil {
					return nil, nil, err
				}
				out[i] = append(out[i], adoptRecord{key: key, value: bytes.Clone(v)})
				full = full || len(out[i]) == limit
			}
			it.Next()
		}
		if full || clk.spent() {
			return out, key, nil
		}
	}
}
