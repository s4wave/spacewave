package s4db

import (
	"bytes"
	"context"
	"slices"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/tidwall/btree"
)

// tentry is one buffered change of a write transaction.
type tentry struct {
	// key is the key.
	key []byte
	// data is the value of a set.
	data []byte
	// del deletes the key.
	del bool
	// expect is the offset of the value a cleaner's move replaces. The move
	// applies only while the key still holds it. Zero for a transaction's
	// own changes.
	expect uint64
}

// lessTentry orders changes by key.
func lessTentry(a, b tentry) bool {
	return bytes.Compare(a.key, b.key) < 0
}

// newChanges returns an empty change buffer.
func newChanges() *btree.BTreeG[tentry] {
	return btree.NewBTreeGOptions(lessTentry, btree.Options{NoLocks: true})
}

// maxKnownEntries bounds the per-transaction snapshot lookup cache so a write
// transaction that reads millions of keys before writing a few stays bounded.
const maxKnownEntries = 65536

// knownValue caches a key's snapshot metadata (without inline payload bytes)
// for a write transaction so Commit avoids re-reading it from runs.
type knownValue struct {
	// val is the snapshot value with inline stripped.
	val value
	// found reports whether the key existed in the snapshot.
	found bool
}

// stripInline returns v without its inline slice so a cached value never pins
// shared run or memtable buffers.
func stripInline(v value) value {
	v.inline = nil
	return v
}

// Tx is a transaction on one snapshot. A write transaction buffers its
// changes and holds the writer lock, or, opened optimistically, records what
// it reads and takes the lock only at Commit.
type Tx struct {
	// db is the database.
	db *DB
	// st is the snapshot.
	st *state
	// stripe is the counter of st holding the snapshot.
	stripe int
	// changes buffers the writes of a write transaction. nil when read-only.
	changes *btree.BTreeG[tentry]
	// known caches snapshot metadata for keys read or pre-resolved during a
	// write transaction so Commit reuses them instead of re-reading runs under
	// the writer lock. Every entry reflects t.st.
	known map[string]knownValue
	// reads records the snapshot reads of an optimistic write transaction.
	// nil otherwise.
	reads *readSet
	// atCommit holds the writes an optimistic transaction deferred to its
	// commit, in order.
	atCommit []func(context.Context, kvtx.Tx) error
	// committed is the seq a commit that wrote changes published.
	committed uint64
	// bound, unless nil, is the context the transaction was opened with
	// under kvtx.WithBoundReads: once it ends, every read fails with its
	// error, whatever context the read carries.
	bound context.Context
	// background reports that this transaction was opened with a background
	// context, so data-block reads bypass the block cache via pooled scratch.
	background bool
	// bgCache points to the DB-owned cache of verified immutable run blocks
	// shared by background reads while this transaction is live. Detached on
	// Commit/Discard; cleared on DB.Close.
	bgCache *bgBlockCache
	// done is set after Commit or Discard.
	done bool
}

// Size returns the number of keys.
func (t *Tx) Size(ctx context.Context) (uint64, error) {
	// A finished transaction has no snapshot.
	if t.done {
		return 0, kvtx.ErrDiscarded
	}
	if t.reads != nil {
		t.reads.all = true
	}

	// Adjust the snapshot's count by each buffered change that adds or
	// removes a key.
	n := t.st.m.count
	var err error
	if t.changes != nil {
		t.changes.Scan(func(c tentry) bool {
			var found bool
			_, found, err = t.db.lookup(t.st, c.key)
			switch {
			case err != nil:
				return false
			case found && c.del:
				n--
			case !found && !c.del:
				n++
			}
			return true
		})
	}
	return uint64(max(n, 0)), err
}

// Get returns the value of key. The caller owns the returned bytes.
func (t *Tx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	// Check the transaction, the key and ctx.
	switch {
	case t.done:
		return nil, false, kvtx.ErrDiscarded
	case len(key) == 0:
		return nil, false, kvtx.ErrEmptyKey
	case t.ended(ctx) != nil:
		return nil, false, t.ended(ctx)
	}

	// A buffered change decides the key.
	if t.changes != nil {
		if c, ok := t.changes.Get(tentry{key: key}); ok {
			return bytes.Clone(c.data), !c.del, nil
		}
	}

	// Otherwise read the snapshot, bypassing data-block caching via pooled
	// scratch for background transactions.
	t.read(key)
	var sc *getScratch
	if t.background {
		sc = borrowScratch()
		sc.bgCache = t.bgCache
		defer returnScratch(sc)
	}
	v, found, err := t.db.lookupWith(t.st, key, sc)
	if err != nil {
		return nil, false, err
	}
	t.remember(key, v, found)
	if !found {
		return nil, false, nil
	}

	// Copy inline bytes out of shared memory or read referenced value bytes.
	data, err := t.db.readValueWith(v, !t.background, t.background)
	if err != nil {
		return nil, false, err
	}
	if !v.isRef() {
		data = bytes.Clone(data)
	}
	return data, true, nil
}

// GetBatch returns owned values in caller order. Buffered changes decide
// their keys. The rest are read from the snapshot in key order, so adjacent
// keys share blocks, with up to lookupInFlight index and value reads in
// flight.
func (t *Tx) GetBatch(ctx context.Context, keys [][]byte) ([][]byte, []bool, error) {
	// Answer the buffered changes, and order the rest by key.
	values := make([][]byte, len(keys))
	found := make([]bool, len(keys))
	order, err := t.batchSnapshot(ctx, keys, func(i int, c tentry) {
		values[i], found[i] = bytes.Clone(c.data), !c.del
	})
	if err != nil {
		return nil, nil, err
	}

	// Look the rest up and read their values into the caller's slots. A
	// reference is read into a new buffer, and an inline value is copied out
	// of the shared memory.
	var seen []knownValue
	if t.changes != nil && len(t.known) < maxKnownEntries {
		seen = make([]knownValue, len(keys))
	}
	err = t.db.lookupEachWith(t.st, keys, order, !t.background, t.bgCache, func(i int, v value, ok bool) error {
		// Record snapshot metadata for write transactions before reading value bytes.
		if seen != nil {
			seen[i] = knownValue{val: stripInline(v), found: ok}
		}
		if !ok {
			return nil
		}
		data, err := t.db.readValueWith(v, !t.background, t.background)
		if err != nil {
			return err
		}
		if !v.isRef() {
			data = bytes.Clone(data)
		}
		values[i], found[i] = data, true
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if seen != nil {
		t.rememberBatch(keys, order, seen)
	}
	return values, found, nil
}

// ExistsBatch reports the presence of keys in caller order, as GetBatch
// finds them, without reading any value.
func (t *Tx) ExistsBatch(ctx context.Context, keys [][]byte) ([]bool, error) {
	// Answer the buffered changes and order the remaining keys.
	found := make([]bool, len(keys))
	order, err := t.batchSnapshot(ctx, keys, func(i int, c tentry) {
		found[i] = !c.del
	})
	if err != nil {
		return nil, err
	}

	// Look the rest up in key order and remember metadata for write commits.
	var seen []knownValue
	if t.changes != nil && len(t.known) < maxKnownEntries {
		seen = make([]knownValue, len(keys))
	}
	err = t.db.lookupEachWith(t.st, keys, order, !t.background, t.bgCache, func(i int, v value, ok bool) error {
		if seen != nil {
			seen[i] = knownValue{val: stripInline(v), found: ok}
		}
		found[i] = ok
		return nil
	})
	if err != nil {
		return nil, err
	}
	if seen != nil {
		t.rememberBatch(keys, order, seen)
	}
	return found, nil
}

// batchSnapshot checks a batch read, passes each key a buffered change
// decides to change with its caller index, records a snapshot read of the
// rest, and returns the rest's caller indices in key order.
func (t *Tx) batchSnapshot(ctx context.Context, keys [][]byte, change func(i int, c tentry)) ([]int, error) {
	// Check the transaction and keys.
	if t.done {
		return nil, kvtx.ErrDiscarded
	}
	for _, key := range keys {
		if len(key) == 0 {
			return nil, kvtx.ErrEmptyKey
		}
	}

	// Answer the buffered changes, and order the rest by key.
	order := make([]int, 0, len(keys))
	for i, key := range keys {
		if t.changes != nil {
			if c, ok := t.changes.Get(tentry{key: key}); ok {
				change(i, c)
				continue
			}
		}
		order = append(order, i)
	}
	slices.SortFunc(order, func(i, j int) int { return bytes.Compare(keys[i], keys[j]) })
	if err := t.ended(ctx); err != nil {
		return nil, err
	}
	for _, i := range order {
		t.read(keys[i])
	}
	return order, nil
}

// ended returns the error of ctx, or of the transaction's bound, once either
// ended.
func (t *Tx) ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil || t.bound == nil {
		return err
	}
	return t.bound.Err()
}

// Exists reports whether key is present.
func (t *Tx) Exists(ctx context.Context, key []byte) (bool, error) {
	// Require an active transaction, a nonempty key and a live ctx.
	switch {
	case t.done:
		return false, kvtx.ErrDiscarded
	case len(key) == 0:
		return false, kvtx.ErrEmptyKey
	case t.ended(ctx) != nil:
		return false, t.ended(ctx)
	}

	// Let a buffered change decide presence before reading the snapshot.
	if t.changes != nil {
		if c, ok := t.changes.Get(tentry{key: key}); ok {
			return !c.del, nil
		}
	}

	// Test presence in the pinned snapshot, using pooled scratch on background
	// transactions and caching snapshot metadata for write commits.
	t.read(key)
	var sc *getScratch
	if t.background {
		sc = borrowScratch()
		sc.bgCache = t.bgCache
		defer returnScratch(sc)
	}
	v, found, err := t.db.lookupWith(t.st, key, sc)
	if err == nil {
		t.remember(key, v, found)
	}
	return found, err
}

// Set buffers a write of key.
func (t *Tx) Set(ctx context.Context, key, value []byte) error {
	// Validate the transaction, key, and value before retaining the write.
	if err := t.writable(key); err != nil {
		return err
	}
	if int64(len(value)) > MaxValueSize {
		return ErrValueTooLarge
	}

	// Retain independent bytes until the transaction commits or discards.
	t.changes.Set(tentry{key: bytes.Clone(key), data: bytes.Clone(value)})
	return nil
}

// Delete buffers a deletion of key.
func (t *Tx) Delete(ctx context.Context, key []byte) error {
	if err := t.writable(key); err != nil {
		return err
	}
	t.changes.Set(tentry{key: bytes.Clone(key), del: true})
	return nil
}

// read records a snapshot read of key in an optimistic transaction.
func (t *Tx) read(key []byte) {
	if t.reads != nil {
		t.reads.addKey(key)
	}
}

// writable checks that the transaction may write key.
func (t *Tx) writable(key []byte) error {
	switch {
	case t.done:
		return kvtx.ErrDiscarded
	case t.changes == nil:
		return kvtx.ErrNotWrite
	case len(key) == 0:
		return kvtx.ErrEmptyKey
	case len(key) > MaxKeySize:
		return ErrKeyTooLong
	}
	return nil
}

// ScanPrefix calls cb with each key and value under prefix in key order.
func (t *Tx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	// Hold an iterator over the snapshot and buffered changes.
	it := t.iterate(prefix, false)
	defer it.Close()

	// Deliver the prefix's key and value pairs in key order.
	for it.Next() {
		v, err := it.Value()
		if err != nil {
			return err
		}
		if err := cb(it.Key(), v); err != nil {
			return err
		}
	}
	return it.Err()
}

// ScanPrefixKeys calls cb with each key under prefix in key order.
func (t *Tx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	// Hold an iterator over the snapshot and buffered changes.
	it := t.iterate(prefix, false)
	defer it.Close()

	// Deliver the prefix's keys in key order.
	for it.Next() {
		if err := cb(it.Key()); err != nil {
			return err
		}
	}
	return it.Err()
}

// ScanPrefixLens calls cb with each key under prefix and its value's length in
// key order. It reads only the index, never a value chunk, so a scan of a
// large file costs its index rather than its values.
func (t *Tx) ScanPrefixLens(ctx context.Context, prefix []byte, cb func(key []byte, n int) error) error {
	// Hold an iterator over the snapshot and buffered changes.
	it := t.iterate(prefix, false)
	defer it.Close()

	// Deliver the prefix's keys and value lengths in key order.
	for it.Next() {
		if err := cb(it.Key(), it.ValueLen()); err != nil {
			return err
		}
	}
	return it.Err()
}

// Iterate returns an iterator over keys under prefix, always in key order,
// which fails once ctx or the transaction's bound ends, as Get and Exists
// do.
func (t *Tx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	it := t.iterate(prefix, reverse)
	it.ctx = ctx
	return it
}

// iterate returns an iterator over keys under prefix, failing at once when
// the transaction is done, and once the transaction's bound ends.
func (t *Tx) iterate(prefix []byte, reverse bool) *Iterator {
	// Open the iterator under the transaction's bound.
	it := newIterator(t.db, t.st, t.changes, prefix, reverse, !t.background)
	it.bound = t.bound

	// Record the range it reads, and fail it on a done transaction.
	switch {
	case t.reads == nil:
	case t.reads.ranged:
		it.reads = t.reads
	default:
		t.reads.addPrefix(prefix)
	}
	if t.done {
		it.err = kvtx.ErrDiscarded
	}
	return it
}

// Commit writes the changes and returns once they are durable, or commits
// them ordered when ctx carries kvtx.WithOrderedCommitContext.
func (t *Tx) Commit(ctx context.Context) error {
	return t.commit(ctx, kvtx.IsOrderedCommitContext(ctx))
}

// CommitOrdered writes the changes ordered after earlier commits without
// waiting for the drive to persist them. The next durable commit, or the
// deadline flush, makes them durable.
func (t *Tx) CommitOrdered(ctx context.Context) error {
	return t.commit(ctx, true)
}

// commit finishes the transaction, writing its changes.
func (t *Tx) commit(ctx context.Context, ordered bool) error {
	// A read-only transaction has nothing to write.
	if t.done {
		return kvtx.ErrDiscarded
	}
	if t.changes == nil {
		t.Discard()
		return nil
	}

	// Take the writer lock now for an optimistic transaction, moving it onto
	// the current state when its reads still hold there, then run the writes
	// it deferred to this point.
	db := t.db
	if t.reads != nil {
		// Reads alone serialize at the snapshot. A durable commit still
		// makes the commits its snapshot holds durable, as a locked one
		// does, so a caller that commits to flush what came before gets it.
		if t.changes.Len() == 0 && len(t.atCommit) == 0 {
			seq := t.st.seq
			t.Discard()
			if ordered {
				kvtx.RecordDurability(ctx, kvtx.NewDurabilityPosition(func(ctx context.Context) error { return db.flush.waitDurable(ctx, seq) }))
				return nil
			}
			return db.flush.syncThrough(durableWait(ctx), seq)
		}
		t.resolveChanges()
		if err := t.lockValidated(ctx); err != nil {
			t.done = true
			db.endWrite()
			return err
		}
		t.reads = nil
		for _, fn := range t.atCommit {
			if err := fn(ctx, t); err != nil {
				t.Discard()
				return err
			}
		}
		t.atCommit = nil
	}

	// Collect the changes in key order.
	t.done = true
	changes := make([]tentry, 0, t.changes.Len())
	t.changes.Scan(func(c tentry) bool {
		changes = append(changes, c)
		return true
	})

	// Write them against the published state, which the writer lock keeps
	// current, unless a flush failed.
	defer db.endWrite()
	if db.sched != nil {
		defer db.sched.fg.begin()()
	}
	err := db.failure()
	if err == nil {
		base := db.cur.Load()
		var known map[string]knownValue
		if base.seq == t.st.seq {
			known = t.known
		}
		err = db.w.commit(ctx, base, changes, false, known)
	}

	// Detach the DB-owned background cache before releasing the snapshot and lock.
	t.bgCache = nil
	db.release(t.st, t.stripe)
	seq := db.cur.Load().seq
	db.w.unlock()
	if err != nil {
		return err
	}

	// Record the published seq, then make it durable unless ordered.
	t.committed = seq
	raiseSeq(&db.committedSeq, seq)
	if ordered {
		raiseSeq(&db.orderedSeq, seq)
		db.flush.ordered()
		kvtx.RecordDurability(ctx, kvtx.NewDurabilityPosition(func(ctx context.Context) error { return db.flush.waitDurable(ctx, seq) }))
		return nil
	}

	// Flush outside the writer lock, sharing the flush with concurrent
	// commits.
	return db.flush.syncThrough(durableWait(ctx), seq)
}

// durableWait returns the context a commit waits for its durable flush
// under. The commit is published by then, so readers already see it: a commit
// that returned on cancellation would report a write as failed that a reader
// takes for stored and a power loss may drop. So the wait ignores
// cancellation and ends only when the flush covers the commit or fails,
// which fails the handle. kvtx.FailStopOff restores the cancellable wait.
func durableWait(ctx context.Context) context.Context {
	if kvtx.FailStopOff {
		return ctx
	}
	return context.WithoutCancel(ctx)
}

// Discard ends the transaction without writing.
func (t *Tx) Discard() {
	// Leave an already finished transaction alone.
	if t.done {
		return
	}

	// Release the snapshot and any writer lock without publishing changes.
	t.done = true
	t.bgCache = nil
	t.db.release(t.st, t.stripe)
	if t.changes != nil {
		if t.reads == nil {
			t.db.w.unlock()
		}
		t.db.endWrite()
	}
}

// remember records key's snapshot metadata for a write transaction so Commit
// does not re-read it from runs under the writer lock.
func (t *Tx) remember(key []byte, v value, found bool) {
	if t.changes == nil || len(t.known) >= maxKnownEntries {
		return
	}
	if t.known == nil {
		t.known = make(map[string]knownValue)
	}
	t.known[string(key)] = knownValue{val: stripInline(v), found: found}
}

// rememberBatch records the snapshot metadata of the keys that order selects.
// The first batch sizes the map for itself, so a transaction that reads one
// large batch does not grow the map a doubling at a time.
func (t *Tx) rememberBatch(keys [][]byte, order []int, seen []knownValue) {
	if t.known == nil {
		t.known = make(map[string]knownValue, min(len(order), maxKnownEntries))
	}
	for _, i := range order {
		t.remember(keys[i], seen[i].val, seen[i].found)
	}
}

// resolveChanges looks up each changed key's old value in the optimistic
// transaction's snapshot, skipping keys already remembered by earlier reads in
// this transaction, and stores the results in t.known. Once Commit takes the
// writer lock, writer.commit reuses every entry still valid at base instead of
// re-reading runs under the writer lock. For foreground transactions this also
// warms the block cache before taking the lock. A failed lookup is left for
// the commit to report.
func (t *Tx) resolveChanges() {
	// Collect only changed keys not already answered from t.st.
	var missing [][]byte
	t.changes.Scan(func(c tentry) bool {
		if _, ok := t.known[string(c.key)]; !ok {
			missing = append(missing, c.key)
		}
		return true
	})
	if len(missing) == 0 {
		return
	}

	// Look up the remaining keys outside the writer lock and cache their metadata.
	resolved := make([]knownValue, len(missing))
	err := t.db.lookupEachWith(t.st, missing, nil, !t.background, t.bgCache, func(i int, v value, found bool) error {
		resolved[i] = knownValue{val: stripInline(v), found: found}
		return nil
	})
	if err != nil {
		return
	}
	if t.known == nil {
		t.known = make(map[string]knownValue, len(missing))
	}
	for i, key := range missing {
		t.known[string(key)] = resolved[i]
	}
}

// pruneKnown drops cached snapshot entries that a commit between snap and base
// (including cleaner value moves) may have altered, so every remaining entry
// in t.known matches base exactly.
func (t *Tx) pruneKnown(snap, base *state) {
	if len(t.known) == 0 || base.seq == snap.seq {
		return
	}
	if base.keptFrom > snap.seq {
		t.known = nil
		return
	}
	for k := range t.known {
		// Keys already validated by changedSince(snap, base, t.reads) are
		// proven unchanged between snap and base.
		if t.reads != nil {
			if _, ok := t.reads.keys[k]; ok {
				continue
			}
		}
		if base.changedAt([]byte(k), snap.seq) {
			delete(t.known, k)
		}
	}
}

// lockValidated takes the writer lock for an optimistic transaction and
// moves it onto the state the lock caught up to, when no commit since its
// snapshot changed a key it read. Otherwise it releases the lock and the
// snapshot and returns kvtx.ErrConflict.
func (t *Tx) lockValidated(ctx context.Context) error {
	// Take the lock and acquire the state it caught up to.
	db := t.db
	if err := db.w.lock(ctx); err != nil {
		t.bgCache = nil
		db.release(t.st, t.stripe)
		return err
	}

	// Validate reads against base, then detach bgCache before releasing snap.
	snap := t.st
	base, stripe := db.acquire()
	conflict := changedSince(snap, base, t.reads)
	if !conflict {
		t.pruneKnown(snap, base)
	}
	t.bgCache = nil
	db.release(snap, t.stripe)
	t.st, t.stripe = base, stripe

	// Refuse the commit when a later commit changed what it read.
	if conflict {
		db.release(base, stripe)
		db.w.unlock()
		return kvtx.ErrConflict
	}
	return nil
}

// AtCommit defers fn to the commit of an optimistic transaction, after its
// reads validate, holding the writer lock, against the current state and this
// transaction's writes. A transaction holding the lock runs fn at once.
func (t *Tx) AtCommit(ctx context.Context, fn func(context.Context, kvtx.Tx) error) error {
	// Require a live write transaction.
	switch {
	case t.done:
		return kvtx.ErrDiscarded
	case t.changes == nil:
		return kvtx.ErrNotWrite
	}

	// Run fn now under the lock, or keep it for the commit.
	if t.reads == nil {
		return fn(ctx, t)
	}
	t.atCommit = append(t.atCommit, fn)
	return nil
}

// raiseSeq raises v to seq unless it holds a newer one already. Commits
// record their seq after leaving the writer lock, so they can arrive out of
// order.
func raiseSeq(v *atomic.Uint64, seq uint64) {
	for {
		cur := v.Load()
		if cur >= seq || v.CompareAndSwap(cur, seq) {
			return
		}
	}
}

// _ is a type assertion
var (
	_ kvtx.OrderedCommitTx = (*Tx)(nil)
	_ kvtx.BatchTxOps      = (*Tx)(nil)
	_ kvtx.AtCommitTxOps   = (*Tx)(nil)
)
