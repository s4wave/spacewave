//go:build !js && !wasip1

package store_kvtx_bolt

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	bdb "github.com/aperturerobotics/bbolt"
	"github.com/s4wave/spacewave/db/kvtx"
)

// flushInterval is how long unflushed writes can sit before a periodic commit.
const flushInterval = 100 * time.Millisecond

// BatchStore wraps a bolt Store and coalesces multiple write transactions
// into a single BoltDB write transaction, committing every batchSize writes.
//
// This dramatically reduces fsync overhead for bulk write workloads like
// git imports where each block results in a separate PutBlock call.
//
// Read transactions pass through to the underlying BoltDB directly.
// Write transactions buffer their operations locally and apply them to the
// shared BoltDB write tx at Commit. The real commit happens when the batch
// is full, Flush is called, or the periodic flush timer fires (100ms after
// the first unflushed write).
type BatchStore struct {
	store     *Store
	batchSize int

	mu          sync.Mutex
	writeTx     *bdb.Tx
	pending     int
	flushCancel chan struct{} // closed to cancel the periodic flush goroutine

	stats BatchStats
}

// GetDB returns the bolt DB.
func (b *BatchStore) GetDB() *bdb.DB {
	return b.store.GetDB()
}

// NewBatchStore constructs a BatchStore wrapping the given bolt Store.
// batchSize controls how many write transactions are coalesced into one
// BoltDB write transaction. A value of 0 or 1 disables batching.
func NewBatchStore(store *Store, batchSize int) *BatchStore {
	if batchSize < 1 {
		batchSize = 1
	}
	return &BatchStore{store: store, batchSize: batchSize}
}

// GetStats returns the batch stats.
func (b *BatchStore) GetStats() (writes, commits int64) {
	return b.stats.Writes.Load(), b.stats.Commits.Load()
}

// NewTransaction returns a new transaction.
// Write transactions are batched; read transactions pass through.
func (b *BatchStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Flush pending batch writes before opening a read transaction.
	if !write {
		// Flush pending writes so read transactions see the latest state.
		b.mu.Lock()
		err := b.flush()
		b.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return b.store.NewTransaction(ctx, false)
	}

	// Open the shared Bolt write transaction under the batch mutex.
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writeTx == nil {
		var err error
		b.writeTx, err = b.store.beginBatchTransaction()
		if err != nil {
			return nil, err
		}
		b.pending = 0
	}
	return &batchTx{batch: b, bucket: b.store.bucket}, nil
}

// Flush commits any pending batched writes.
func (b *BatchStore) Flush() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.flush()
}

// flush commits the current write tx. Must hold mu.
func (b *BatchStore) flush() error {
	// Commit the pending Bolt batch and clear its flush state.
	if b.writeTx == nil {
		return nil
	}
	if b.flushCancel != nil {
		close(b.flushCancel)
		b.flushCancel = nil
	}
	err := b.store.commit(b.writeTx, b.writeTx.Commit)
	b.writeTx = nil
	b.pending = 0
	b.stats.Commits.Add(1)
	return err
}

// timerFlush is spawned as a goroutine when the first write in a batch
// is committed. It waits flushInterval then commits pending writes,
// bounding worst-case data loss to flushInterval.
func (b *BatchStore) timerFlush(cancel chan struct{}) {
	timer := time.NewTimer(flushInterval)
	defer timer.Stop()
	select {
	case <-timer.C:
		b.mu.Lock()
		if b.flushCancel == cancel {
			_ = b.flush()
		}
		b.mu.Unlock()
	case <-cancel:
	}
}

// Execute executes the store (no-op, satisfies controller interface).
func (b *BatchStore) Execute(ctx context.Context) error {
	return nil
}

// batchTx is a virtual write transaction within a batch.
type batchTx struct {
	batch  *BatchStore
	bucket []byte
	done   bool
	// writes holds this transaction's last write to each key. A nil value
	// deletes the key. They are applied to the shared BoltDB write tx at
	// Commit, so an abandoned or discarded transaction never touches shared
	// state and never blocks other transactions or a flush.
	writes map[string][]byte
}

// write buffers the last write to key. A nil value deletes the key.
func (t *batchTx) write(key, value []byte) error {
	// Refuse a write no commit would apply.
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}
	if t.done {
		return kvtx.ErrDiscarded
	}

	// Replace the key's buffered write.
	if t.writes == nil {
		t.writes = make(map[string][]byte)
	}
	t.writes[string(key)] = value
	return nil
}

// view runs fn on the stored bucket under the batch mutex. The bucket is nil
// before its first write.
//
// A flush ends the shared write transaction while this transaction is open.
// The batch's writes are then committed, so view reads them from a Bolt read
// transaction rather than finding an empty store.
func (t *batchTx) view(fn func(bkt *bdb.Bucket) error) error {
	// Read the shared write transaction, which holds the unflushed commits.
	t.batch.mu.Lock()
	defer t.batch.mu.Unlock()
	if tx := t.batch.writeTx; tx != nil {
		return fn(tx.Bucket(t.bucket))
	}

	// Read the flushed file unless the store failed.
	if err := t.batch.store.flusher.Failed(); err != nil {
		return err
	}
	return t.batch.store.db.View(func(tx *bdb.Tx) error {
		return fn(tx.Bucket(t.bucket))
	})
}

// Set sets the value of a key.
func (t *batchTx) Set(ctx context.Context, key, value []byte) error {
	if err := t.write(key, append([]byte{}, value...)); err != nil {
		return err
	}
	t.batch.stats.Writes.Add(1)
	return nil
}

// Delete deletes a key.
func (t *batchTx) Delete(ctx context.Context, key []byte) error {
	return t.write(key, nil)
}

// Get returns values for the key, including this transaction's buffered
// writes.
func (t *batchTx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	// Resolve the key from this transaction's buffered writes first.
	if len(key) == 0 {
		return nil, false, kvtx.ErrEmptyKey
	}
	if value, ok := t.writes[string(key)]; ok {
		return slices.Clone(value), value != nil, nil
	}

	// Copy the stored value, which is only valid inside the view.
	var value []byte
	err := t.view(func(bkt *bdb.Bucket) error {
		if bkt != nil {
			value = slices.Clone(bkt.Get(key))
		}
		return nil
	})
	return value, value != nil, err
}

// Exists checks if a key exists, including this transaction's buffered
// writes.
func (t *batchTx) Exists(ctx context.Context, key []byte) (bool, error) {
	_, found, err := t.Get(ctx, key)
	return found, err
}

// Size returns the number of keys in the store, including this
// transaction's buffered writes.
func (t *batchTx) Size(ctx context.Context) (uint64, error) {
	// Count the stored keys this transaction does not write. Bucket statistics
	// miss keys written earlier in the shared Bolt transaction, so walk the
	// keys.
	var size uint64
	err := t.view(func(bkt *bdb.Bucket) error {
		if bkt == nil {
			return nil
		}
		c := bkt.Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			if _, ok := t.writes[string(k)]; !ok {
				size++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	// Count the keys this transaction sets.
	for _, value := range t.writes {
		if value != nil {
			size++
		}
	}
	return size, nil
}

// mergedEntries returns the merged view of the bolt bucket and this
// transaction's buffered writes for the prefix, sorted by key. Without values
// it leaves the stored values uncopied.
func (t *batchTx) mergedEntries(prefix []byte, values bool) ([]kvEntry, error) {
	// Copy the stored entries this transaction does not write, reading only
	// the prefix's range.
	var entries []kvEntry
	err := t.view(func(bkt *bdb.Bucket) error {
		if bkt == nil {
			return nil
		}
		c := bkt.Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			if _, ok := t.writes[string(k)]; ok {
				continue
			}
			entry := kvEntry{key: slices.Clone(k)}
			if values {
				entry.value = slices.Clone(v)
			}
			entries = append(entries, entry)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Include the keys this transaction sets, then sort the merged entries.
	for key, value := range t.writes {
		if value != nil && strings.HasPrefix(key, string(prefix)) {
			entries = append(entries, kvEntry{key: []byte(key), value: value})
		}
	}
	slices.SortFunc(entries, func(a, b kvEntry) int {
		return bytes.Compare(a.key, b.key)
	})
	return entries, nil
}

// ScanPrefix iterates over keys with a prefix.
func (t *batchTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	// Collect the merged view, so the callback runs outside the batch mutex.
	entries, err := t.mergedEntries(prefix, true)
	if err != nil {
		return err
	}

	// Deliver each entry in key order.
	for _, e := range entries {
		if err := cb(e.key, e.value); err != nil {
			return err
		}
	}
	return nil
}

// ScanPrefixKeys iterates over keys only with a prefix.
func (t *batchTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	// Collect the merged keys, so the callback runs outside the batch mutex.
	entries, err := t.mergedEntries(prefix, false)
	if err != nil {
		return err
	}

	// Deliver each key in order.
	for _, e := range entries {
		if err := cb(e.key); err != nil {
			return err
		}
	}
	return nil
}

// Iterate returns an iterator over the merged view of the bolt bucket
// and this transaction's buffered writes.
func (t *batchTx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	// Collect the merged view, in iteration order.
	entries, err := t.mergedEntries(prefix, true)
	if err != nil {
		return kvtx.NewErrIterator(err)
	}
	if reverse {
		slices.Reverse(entries)
	}
	return newSliceIterator(entries, reverse)
}

// Commit commits this virtual transaction by applying its buffered writes
// to the shared BoltDB write tx. If the batch is full, the underlying
// BoltDB tx is committed. Otherwise, a periodic flush goroutine ensures
// the batch is committed within flushInterval even if no more writes
// arrive. It returns kvtx.ErrDiscarded after Commit or Discard.
func (t *batchTx) Commit(ctx context.Context) error {
	// Finish this batch transaction at most once.
	if t.done {
		return kvtx.ErrDiscarded
	}
	t.done = true

	// Acquire the shared Bolt write transaction for this commit.
	b := t.batch
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writeTx == nil {
		var err error
		b.writeTx, err = b.store.beginBatchTransaction()
		if err != nil {
			return err
		}
		b.pending = 0
	}

	// Apply this transaction's buffered writes to the shared Bolt bucket, in
	// key order so neighboring keys share Bolt's page lookups.
	bkt, err := b.writeTx.CreateBucketIfNotExists(t.bucket)
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(t.writes)) {
		value := t.writes[key]
		if value == nil {
			if err := bkt.Delete([]byte(key)); err != nil {
				return err
			}
			continue
		}
		if err := bkt.Put([]byte(key), value); err != nil {
			return err
		}
	}

	// Flush a full batch or arm its pending-write deadline.
	b.pending++
	if b.pending >= b.batchSize {
		return b.flush()
	}
	if b.flushCancel == nil {
		ch := make(chan struct{})
		b.flushCancel = ch
		go b.timerFlush(ch)
	}
	return nil
}

// Discard discards this virtual transaction. Its buffered writes are
// dropped; shared state is untouched.
func (t *batchTx) Discard() {
	t.done = true
	t.writes = nil
}

// _ is a type assertion
var (
	_ kvtx.Store = (*BatchStore)(nil)
	_ kvtx.Tx    = (*batchTx)(nil)
)
