package kvtx

import (
	"bytes"
	"cmp"
	"context"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/tidwall/btree"
)

// maxWriteTombstones allows one deleted singleton in a bounded probe. A
// cursor-led log walk needs no committed tombstones. Deletes in the current
// slice have not committed, so they do not count toward this limit, and
// neither do the crossings of a scan writerScans names.
const maxWriteTombstones = 1

// seekGuard reports a writer that iterates over too many deleted liveness keys.
// The deletion history follows the backing store across Volume opens.
type seekGuard struct {
	// Store opens the backing transactions.
	kvtx.Store
	// t receives failures even when the caller handles the transaction error.
	t *testing.T
	// mtx orders committed deletion history across writer handoffs.
	mtx sync.Mutex
	// deleted tracks committed deletes until a committed write sets the key.
	deleted *btree.BTreeG[string]
	// foregroundWrites counts the write transactions opened without the
	// background marker, which take foreground writer admission.
	foregroundWrites atomic.Uint64
}

// newSeekGuard guards the write transactions of store.
func newSeekGuard(t *testing.T, store kvtx.Store) *seekGuard {
	return &seekGuard{Store: store, t: t, deleted: btree.NewBTreeG(cmp.Less[string])}
}

// newGuardedStore builds the store shared by in-memory Volume test opens.
func newGuardedStore(t *testing.T) *seekGuard {
	return newSeekGuard(t, store_kvtx_inmem.NewStore())
}

// NewTransaction guards iteration only in a write transaction.
func (s *seekGuard) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Open the backing store's snapshot or acquire its writer turn.
	if write && !block.IsBackground(ctx) {
		s.foregroundWrites.Add(1)
	}
	tx, err := s.Store.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}

	// Keep this write's mutations separate until it commits. An optimistic
	// native store takes the writer turn only in its commit callback.
	_, canDefer := tx.(kvtx.AtCommitTxOps)
	return &seekGuardTx{
		Tx:         tx,
		store:      s,
		changed:    make(map[string]bool),
		reported:   make(map[string]bool),
		optimistic: canDefer && kvtx.IsOptimisticContext(ctx),
	}, nil
}

// SupportsAtomicCommit forwards the store's atomicity contract.
func (s *seekGuard) SupportsAtomicCommit() bool {
	store, ok := s.Store.(kvtx.AtomicCommitStore)
	return ok && store.SupportsAtomicCommit()
}

// SupportsBoundReads forwards whether the backing store bounds reads, which
// its transactions keep under the guard.
func (s *seekGuard) SupportsBoundReads() bool {
	store, ok := s.Store.(kvtx.BoundReadsStore)
	return ok && store.SupportsBoundReads()
}

// WritersWaiting forwards the backing store's writer queue.
func (s *seekGuard) WritersWaiting() bool {
	store, ok := s.Store.(kvtx.WriterQueueStore)
	return ok && store.WritersWaiting()
}

// orderedSeekGuard preserves ordered commits on a durable test store.
type orderedSeekGuard struct {
	*seekGuard
	// ordered is the backing store's durability fence.
	ordered kvtx.OrderedCommitStore
}

// newOrderedSeekGuard guards a store without changing its durability contract.
func newOrderedSeekGuard(t *testing.T, store kvtx.OrderedCommitStore) *orderedSeekGuard {
	return &orderedSeekGuard{seekGuard: newSeekGuard(t, store), ordered: store}
}

// Sync makes the backing store's commits durable.
func (s *orderedSeekGuard) Sync(ctx context.Context) error {
	return s.ordered.Sync(ctx)
}

// WaitDurable waits for the backing store's durability fence.
func (s *orderedSeekGuard) WaitDurable(ctx context.Context) error {
	return s.ordered.WaitDurable(ctx)
}

// seekGuardTx tracks mutations and iteration in one write transaction.
type seekGuardTx struct {
	// Tx owns the actual writes.
	kvtx.Tx
	// store holds the committed deletion history.
	store *seekGuard
	// changed maps liveness keys to whether this transaction deletes them.
	changed map[string]bool
	// crossed counts recorded deletions stepped over by this transaction,
	// outside the scans writerScans names.
	crossed int
	// reported holds each named scan this transaction already logged.
	reported map[string]bool
	// optimistic reports that the write body runs against a read snapshot.
	optimistic bool
}

// Set records a key to forget from the deletion history at commit.
func (t *seekGuardTx) Set(ctx context.Context, key, value []byte) error {
	// Stage the value in the backing transaction.
	if err := t.Tx.Set(ctx, key, value); err != nil {
		return err
	}

	// A committed set supersedes a previous deletion.
	if bytes.HasPrefix(key, livenessPrefix) {
		t.changed[string(key)] = false
	}
	return nil
}

// Delete records a key to add to the deletion history at commit.
func (t *seekGuardTx) Delete(ctx context.Context, key []byte) error {
	// Stage the deletion in the backing transaction.
	if err := t.Tx.Delete(ctx, key); err != nil {
		return err
	}

	// Preserve the transaction's final operation for this key.
	if bytes.HasPrefix(key, livenessPrefix) {
		t.changed[string(key)] = true
	}
	return nil
}

// GetBatch preserves the backing store's batch read.
func (t *seekGuardTx) GetBatch(ctx context.Context, keys [][]byte) ([][]byte, []bool, error) {
	return kvtx.GetBatch(ctx, t.Tx, keys)
}

// ExistsBatch preserves the backing store's batch presence probe.
func (t *seekGuardTx) ExistsBatch(ctx context.Context, keys [][]byte) ([]bool, error) {
	return kvtx.ExistsBatch(ctx, t.Tx, keys)
}

// AtCommit defers fn to the backing transaction's commit, handing fn this
// guard so the deferred writes enter its deletion history like the body's.
func (t *seekGuardTx) AtCommit(ctx context.Context, fn func(context.Context, kvtx.Tx) error) error {
	return kvtx.AtCommit(ctx, t.Tx, func(ctx context.Context, _ kvtx.Tx) error {
		return fn(ctx, t)
	})
}

// Commit publishes the mutations with a full commit.
func (t *seekGuardTx) Commit(ctx context.Context) error {
	return t.commit(ctx, func() error { return t.Tx.Commit(ctx) })
}

// CommitOrdered publishes the mutations with an ordered commit.
func (t *seekGuardTx) CommitOrdered(ctx context.Context) error {
	return t.commit(ctx, func() error { return kvtx.CommitOrdered(ctx, t.Tx) })
}

// commit publishes successful mutations before the next writer can count them.
func (t *seekGuardTx) commit(ctx context.Context, commit func() error) error {
	// Only take the history lock once this transaction holds the writer.
	locked := false
	lock := func() {
		t.store.mtx.Lock()
		locked = true
	}
	defer func() {
		if locked {
			t.store.mtx.Unlock()
		}
	}()
	switch {
	case t.optimistic:
		if len(t.changed) == 0 {
			return commit()
		}
		if err := kvtx.AtCommit(ctx, t.Tx, func(context.Context, kvtx.Tx) error {
			lock()
			return nil
		}); err != nil {
			return err
		}
	default:
		lock()
	}

	// Publish the final operation for each liveness key on success.
	if err := commit(); err != nil {
		return err
	}
	for key, deleted := range t.changed {
		if deleted {
			t.store.deleted.Set(key)
			continue
		}
		t.store.deleted.Delete(key)
	}
	return nil
}

// check counts committed deletions crossed in the iterator's prefix on one
// move. from is included on a seek and excluded when advancing past it.
// A nil endpoint denotes the corresponding end of the prefix.
func (t *seekGuardTx) check(prefix, from, to []byte, reverse, advance bool) error {
	// Clip the gap to the prefix and exclude any key the iterator found.
	end, _ := kvtx.PrefixSuccessor(prefix)
	low, high := max(string(prefix), string(from)), string(to)
	skipLow, skipHigh := advance && len(from) != 0, true
	if to == nil {
		high = string(end)
	}
	if reverse {
		low, high = max(string(prefix), string(to)), string(from)
		skipLow, skipHigh = to != nil, advance && len(from) != 0
		if from == nil || end != nil && high >= string(end) {
			high, skipHigh = string(end), true
		}
	}

	// Count only the deleted keys inside this move's range.
	var n int
	t.store.mtx.Lock()
	t.store.deleted.Ascend(low, func(key string) bool {
		if high != "" && (key > high || skipHigh && key == high) {
			return false
		}
		if key != low || !skipLow {
			n++
		}
		return true
	})
	t.store.mtx.Unlock()
	if n == 0 {
		return nil
	}

	// Leave a named scan's crossings off the transaction's count, so a
	// later iteration of the same transaction is judged on its own, and
	// log the scan once so a run shows which of them it met.
	if scan := writerScan(); scan != "" {
		if !t.reported[scan] {
			t.store.t.Logf("%s crossed %d deleted liveness keys at prefix %x", scan, n, prefix)
			t.reported[scan] = true
		}
		return nil
	}
	t.crossed += n
	if t.crossed <= maxWriteTombstones {
		return nil
	}

	// Fail the test even if the caller treats the scan error as recoverable.
	err := errors.Errorf("write transaction crossed %d deleted liveness keys (limit %d) at prefix %x from %x to %x",
		t.crossed, maxWriteTombstones, prefix, from, to)
	t.store.t.Errorf("%v\n%s", err, debug.Stack())
	return err
}

// writerScans names the scans that still iterate deleted keys inside a write
// transaction: the function that runs each, and the Records calls through
// which it scans. The guard passes these and no others, so deleting an entry
// is the check that its scan has moved out of the writer.
//
// The adoption's count passes read a slice of a liveness kind and count it
// in one transaction, so that each record is counted once against the Lands
// between slices. The lease rotation lists every root of the lapsed lease in
// the commit that moves them to the new one, which keeps the roots held
// across the rotation. The stage release lists the stage's roots in the
// commit that releases them.
var writerScans = map[string][]string{
	gcPackage + ".(*adoption).settleLists": {gcPackage + ".(*Records).scanAfter", gcPackage + ".(*Records).scanThrough"},
	gcPackage + ".scanLists":               {gcPackage + ".(*Records).scanAfter", gcPackage + ".(*Records).scanThrough"},
	gcPackage + ".(*adoption).countRoots":  {gcPackage + ".(*Records).scanNamesAfter"},
	kvtxPackage + ".rehold":                {gcPackage + ".(*Records).ListLeaseRoots"},
	kvtxPackage + ".listStageRoots":        {gcPackage + ".(*Records).ListRoots"},
}

// gcPackage and kvtxPackage are the import paths of the functions writerScans
// names.
const (
	gcPackage   = "github.com/s4wave/spacewave/db/block/gc"
	kvtxPackage = "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// writerScan returns the short name of the writerScans entry that makes this
// iteration, or the empty string for an iteration none of them makes.
func writerScan() string {
	// Read the iterator's call stack, innermost call first.
	var callers [32]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers[:])])
	var stack []string
	for {
		frame, more := frames.Next()
		stack = append(stack, frame.Function)
		if !more {
			return namedScan(stack)
		}
	}
}

// namedScan returns the short name of the writerScans entry that makes the
// iteration below stack, whose innermost call comes first, or the empty
// string. An entry makes the iteration only when it called one of its Records
// calls directly and none of its own closures runs beneath that call: a scan
// by another callee, or by a callback the Records call invokes, is charged
// like any other.
func namedScan(stack []string) string {
	for i, fn := range stack {
		// Walk outward to the innermost named function.
		via, ok := writerScans[fn]
		if !ok {
			continue
		}

		// Charge a scan it reaches through any other call.
		if i == 0 || !slices.Contains(via, stack[i-1]) {
			return ""
		}

		// Charge a scan one of its callbacks makes.
		if slices.ContainsFunc(stack[:i], func(inner string) bool { return strings.HasPrefix(inner, fn+".") }) {
			return ""
		}
		return fn[strings.LastIndexByte(fn, '.')+1:]
	}
	return ""
}

// TestNamedScan checks that the guard passes a named scan only for the
// iteration that scan makes itself.
func TestNamedScan(t *testing.T) {
	iter := kvtxPackage + ".(*seekGuardIterator).Next"
	scan := gcPackage + ".(*Records).scan"
	for _, c := range []struct {
		// name describes the call stack.
		name string
		// stack is the call stack, innermost call first.
		stack []string
		// want is the named scan the guard passes, or empty to charge.
		want string
	}{
		{
			name:  "the scan a count pass makes",
			stack: []string{iter, scan, gcPackage + ".(*Records).scanAfter", gcPackage + ".(*adoption).settleLists", gcPackage + ".(*adoption).pass"},
			want:  "settleLists",
		},
		{
			name:  "a scan in the body a list slice runs",
			stack: []string{iter, scan, gcPackage + ".(*Records).addFront", gcPackage + ".(*adoption).pass.func1", gcPackage + ".scanLists"},
		},
		{
			name:  "a scan in another callee of the rotation",
			stack: []string{iter, scan, gcPackage + ".(*Records).Held", kvtxPackage + ".rehold"},
		},
		{
			name:  "a scan in the callback of the stage release's list",
			stack: []string{iter, scan, kvtxPackage + ".listStageRoots.func1", gcPackage + ".(*Records).ListRoots", kvtxPackage + ".listStageRoots"},
		},
		{
			name:  "a scan no entry names",
			stack: []string{iter, scan, gcPackage + ".(*Collector).netLogs"},
		},
	} {
		if got := namedScan(c.stack); got != c.want {
			t.Errorf("%s: namedScan = %q, want %q", c.name, got, c.want)
		}
	}
}

// Iterate returns an iterator that charges gaps between live keys to the writer.
func (t *seekGuardTx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	// A read snapshot consumes no writer time.
	it := t.Tx.Iterate(ctx, prefix, sort, reverse)
	if t.optimistic {
		return it
	}

	// Attribute each movement of a writer's cursor to that transaction.
	return &seekGuardIterator{Iterator: it, tx: t, prefix: prefix, reverse: reverse}
}

// ScanPrefixKeys charges each visited part of the prefix to the writer.
func (t *seekGuardTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	// Use the same movement checks as a caller-owned iterator.
	it := t.Iterate(ctx, prefix, true, false)
	defer it.Close()

	// Stop at the callback's error without charging the unvisited suffix.
	for it.Next() {
		if err := cb(it.Key()); err != nil {
			return err
		}
	}
	return it.Err()
}

// ScanPrefix checks iteration and reads each key's current value for the callback.
func (t *seekGuardTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	return t.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
		value, found, err := t.Get(ctx, key)
		if err != nil || !found {
			return err
		}
		return cb(key, value)
	})
}

// seekGuardIterator checks movement within a writer's prefix.
type seekGuardIterator struct {
	// Iterator owns the underlying cursor.
	kvtx.Iterator
	// tx accumulates the cost of every iterator in the transaction.
	tx *seekGuardTx
	// prefix bounds this iteration.
	prefix []byte
	// reverse reports whether the cursor moves toward smaller keys.
	reverse bool
	// started is set after the first successful move attempt.
	started bool
	// err records a guard failure after the underlying cursor closes.
	err error
	// show stands the cursor on each committed deletion in the prefix, as a
	// store with tombstones does under kvtx.ShowDeleted, so a move crosses
	// none.
	show bool
	// del is, with show, the next committed deletion at or after the cursor
	// that no live key shadows, or nil for none.
	del []byte
	// onDel reports, with show, that the cursor stands on del.
	onDel bool
}

// ShowDeleted makes a forward iterator visit the committed deletions as
// deleted keys, one move each.
func (i *seekGuardIterator) ShowDeleted() bool {
	i.show = !i.reverse
	return i.show
}

// Deleted reports whether the cursor stands on a committed deletion.
func (i *seekGuardIterator) Deleted() bool {
	return i.onDel
}

// Valid reports whether the cursor stands on a live or deleted key.
func (i *seekGuardIterator) Valid() bool {
	return i.onDel || i.Iterator.Valid()
}

// Key returns the key the cursor stands on.
func (i *seekGuardIterator) Key() []byte {
	if i.onDel {
		return i.del
	}
	return i.Iterator.Key()
}

// Value returns the live key's value, or nil on a deleted key.
func (i *seekGuardIterator) Value() ([]byte, error) {
	if i.onDel {
		return nil, nil
	}
	return i.Iterator.Value()
}

// ValueCopy copies the live key's value, or returns nil on a deleted key.
func (i *seekGuardIterator) ValueCopy(dst []byte) ([]byte, error) {
	if i.onDel {
		return nil, nil
	}
	return i.Iterator.ValueCopy(dst)
}

// nextDeleted returns the first committed deletion in the prefix at or
// after from, or after it when past is set, or nil for none.
func (i *seekGuardIterator) nextDeleted(from []byte, past bool) []byte {
	var out []byte
	i.tx.store.mtx.Lock()
	defer i.tx.store.mtx.Unlock()
	i.tx.store.deleted.Ascend(string(from), func(key string) bool {
		if past && key == string(from) {
			return true
		}
		if strings.HasPrefix(key, string(i.prefix)) {
			out = []byte(key)
		}
		return false
	})
	return out
}

// settleDeleted places the cursor on the smaller of the live key and del,
// passing a deletion a live key shadows: one this transaction set again.
func (i *seekGuardIterator) settleDeleted() {
	if i.del != nil && i.Iterator.Valid() && bytes.Equal(i.del, i.Iterator.Key()) {
		i.del = i.nextDeleted(i.del, true)
	}
	i.onDel = i.del != nil && (!i.Iterator.Valid() || bytes.Compare(i.del, i.Iterator.Key()) < 0)
}

// Err returns the first error that ended iteration.
func (i *seekGuardIterator) Err() error {
	return cmp.Or(i.err, i.Iterator.Err())
}

// Seek checks the gap from the requested key to the cursor's destination.
func (i *seekGuardIterator) Seek(key []byte) error {
	// Shift the underlying cursor before counting skipped records.
	if err := i.Iterator.Seek(key); err != nil {
		return cmp.Or(i.err, err)
	}

	// Stand on the first deletion at or after key when showing them.
	if i.show {
		i.started = true
		from := key
		if bytes.Compare(from, i.prefix) < 0 {
			from = i.prefix
		}
		i.del = i.nextDeleted(from, false)
		i.settleDeleted()
		return nil
	}

	// Count from the requested position even when the prefix is exhausted.
	i.started = true
	return i.moved(key, false)
}

// Next checks the gap from the previous position to the next live key.
func (i *seekGuardIterator) Next() bool {
	// Step to the next live or deleted key when showing deletions.
	if i.show {
		return i.nextShown()
	}

	// Take the first move or advance from a live key only once.
	if i.started && !i.Valid() {
		return false
	}
	from := bytes.Clone(i.Key())
	found := i.Iterator.Next()
	i.started = true

	// Charge the gap, including an exhausted prefix's last interval.
	err := i.moved(from, true)
	return found && err == nil
}

// nextShown steps a cursor that shows deletions to the next live or deleted
// key, crossing none.
func (i *seekGuardIterator) nextShown() bool {
	switch {
	case !i.started:
		i.started = true
		i.Iterator.Next()
		i.del = i.nextDeleted(i.prefix, false)
	case i.onDel:
		i.del = i.nextDeleted(i.del, true)
	case i.Iterator.Valid():
		i.Iterator.Next()
	default:
		return false
	}
	i.settleDeleted()
	return i.Valid()
}

// moved charges the skipped range after a successful cursor operation.
func (i *seekGuardIterator) moved(from []byte, advance bool) error {
	// Propagate errors from the backing iterator as its caller expects.
	if i.Iterator.Err() != nil {
		return nil
	}

	// Close the backing cursor on the first guard failure.
	i.err = i.tx.check(i.prefix, from, i.Key(), i.reverse, advance)
	if i.err != nil {
		i.Close()
	}
	return i.err
}

// _ checks the store, transaction and iterator contracts.
var (
	_ kvtx.AtomicCommitStore  = (*seekGuard)(nil)
	_ kvtx.WriterQueueStore   = (*seekGuard)(nil)
	_ kvtx.OrderedCommitStore = (*orderedSeekGuard)(nil)
	_ kvtx.OrderedCommitTx    = (*seekGuardTx)(nil)
	_ kvtx.AtCommitTxOps      = (*seekGuardTx)(nil)
	_ kvtx.DeletedIterator    = (*seekGuardIterator)(nil)
)

// CaptureDurability forwards the fixed backing-store prefix.
func (s *orderedSeekGuard) CaptureDurability() kvtx.DurabilityPosition {
	return s.ordered.CaptureDurability()
}
