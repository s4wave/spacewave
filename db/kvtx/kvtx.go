package kvtx

import (
	"context"
	"errors"
	"time"

	"github.com/s4wave/spacewave/db/tx"
)

// Store is a transactional key/value store.
type Store interface {
	// NewTransaction returns a new transaction against the store.
	// Always call Discard() after finishing with the transaction.
	// The transaction will be read-only unless write is set.
	NewTransaction(ctx context.Context, write bool) (Tx, error)
}

// CoordinationRefreshStore refreshes a store at an external coordination
// boundary before callers open transactions derived from that boundary.
type CoordinationRefreshStore interface {
	// RefreshForCoordinationLock reloads the store's view after the caller
	// takes the external coordination lock.
	RefreshForCoordinationLock() error
}

// WatchEntry is one key/value pair in a watched store snapshot.
type WatchEntry struct {
	// Key is the entry key.
	Key []byte
	// Value is the entry value.
	Value []byte
}

// WatchStore streams key/value snapshots after committed store changes.
type WatchStore interface {
	// WatchPrefix calls cb with the current prefix snapshot and each changed snapshot.
	WatchPrefix(ctx context.Context, prefix []byte, cb func(entries []WatchEntry) error) error
}

// TxOps contains the database transaction operations.
type TxOps interface {
	// Size returns the number of keys in the store.
	Size(ctx context.Context) (uint64, error)
	// Get returns values for a key.
	Get(ctx context.Context, key []byte) (data []byte, found bool, err error)
	// Exists checks if a key exists.
	Exists(ctx context.Context, key []byte) (bool, error)
	// Set sets the value of a key.
	// The write will not be committed until Commit is called.
	Set(ctx context.Context, key, value []byte) error
	// Delete deletes a key.
	// The write will not be committed until Commit is called.
	// Not found should not return an error.
	Delete(ctx context.Context, key []byte) error
	// ScanPrefix iterates over keys with a prefix.
	//
	// Note: neither key nor value should be retained outside cb() without
	// copying.
	//
	// Note: the ordering of the scan is not necessarily sorted.
	ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error
	// ScanPrefixKeys iterates over keys only with a prefix.
	ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error
	// Iterate returns an iterator with a given key prefix.
	//
	// Should always return non-nil, with error field filled if necessary.
	// If sort, iterates in sorted order, reverse reverses the key iteration.
	// The prefix is NOT clipped from the output keys.
	// If !sort, reverse MAY have no effect.
	// Must call Next() or Seek() before valid.
	// Some implementations return BlockIterator.
	// Context is used for the iterator and internally for iterator operations.
	// Return an ErrorIterator if anything goes wrong building the iterator.
	Iterate(ctx context.Context, prefix []byte, sort, reverse bool) Iterator
}

// Iterator iterates over a kvtx Tx store with a given prefix.
// Note: Next() or Seek() must be called before iterator is valid.
type Iterator interface {
	// Err returns any error that has closed the iterator.
	// May return context.Canceled or ErrDiscarded if closed.
	Err() error
	// Valid returns if the iterator points to a valid entry.
	//
	// If err is set, returns false.
	Valid() bool
	// Key returns the current entry key, or nil if not valid.
	//
	// NOTE: even if prefix is set Key does not trim the prefix.
	Key() []byte
	// Value returns the current entry value, or nil if not valid.
	//
	// May cache the value between calls, copy if modifying.
	Value() ([]byte, error)
	// ValueCopy copies the value to the given byte slice and returns it.
	// If the slice is not big enough (cap), ValueCopy must create a new
	// slice and return it.
	// May use the value cached from Value() call as the source of the data.
	// May return nil if !Valid().
	ValueCopy([]byte) ([]byte, error)
	// Next advances to the next entry and returns Valid.
	Next() bool
	// Seek moves the iterator to the first key >= k, or <= k in reverse mode.
	//
	// Pass nil to seek to the beginning, or the end if reversed. Seek
	// positions the iterator, so Next is not needed after it. If prefix is
	// set, k should have the prefix or be nil. Seek does not prepend it.
	// Seek fails in one of three ways: it returns an error without
	// modifying the iterator, it sets the iterator Err and returns nil, or
	// it sets Err and returns the error.
	Seek(k []byte) error
	// Close closes the iterator.
	// Note: it is not necessary to close all iterators before Discard().
	Close()
}

// DeletedIterator is an Iterator that can stand on deleted keys. A store
// that keeps a deleted key as a tombstone until a compaction drops it, as an
// LSM does, steps over every tombstone before the next live key inside one
// Seek or Next, so one call may read without bound. With deleted keys shown
// each tombstone is an entry of its own, which a caller that bounds its work
// by time counts as a step.
type DeletedIterator interface {
	Iterator
	// ShowDeleted makes the iterator stand on each deleted key it reaches,
	// and reports whether it does: a wrapper over an iterator that cannot
	// returns false. Call it before the first Seek or Next.
	ShowDeleted() bool
	// Deleted reports whether the iterator stands on a deleted key, whose
	// Value is nil.
	Deleted() bool
}

// ShowDeleted makes it stand on deleted keys when it can, as
// DeletedIterator describes, and reports whether it does.
func ShowDeleted(it Iterator) bool {
	d, ok := it.(DeletedIterator)
	return ok && d.ShowDeleted()
}

// Deleted reports whether it stands on a deleted key, as DeletedIterator
// describes. An iterator that cannot show deleted keys never does.
func Deleted(it Iterator) bool {
	d, ok := it.(DeletedIterator)
	return ok && d.Deleted()
}

// Tx is a database transaction.
// Concurrent calls are not safe on a single transaction.
type Tx interface {
	// TxOps contains the transaction operations.
	TxOps

	// Tx contains the transaction confirm.
	tx.Tx
}

// OrderedCommitTx is a transaction that can commit with write ordering in place
// of a full durability flush. CommitOrdered finishes the transaction like Commit,
// but a crash may lose it along with later commits, never an earlier one. The
// next Commit makes it durable.
type OrderedCommitTx interface {
	Tx
	// CommitOrdered commits the transaction with write ordering.
	CommitOrdered(ctx context.Context) error
}

// CommitOrdered commits tx with write ordering when it implements
// OrderedCommitTx, and with a full Commit otherwise.
func CommitOrdered(ctx context.Context, tx Tx) error {
	if otx, ok := tx.(OrderedCommitTx); ok {
		return otx.CommitOrdered(ctx)
	}
	return tx.Commit(ctx)
}

// WithOrderedCommit returns tx with Commit replaced by CommitOrdered, for
// callers that commit through a generic transaction runner.
func WithOrderedCommit(tx Tx) Tx {
	return orderedCommitTx{Tx: tx}
}

// orderedCommitTx commits its transaction with write ordering.
type orderedCommitTx struct {
	Tx
}

// Commit commits the transaction with write ordering when supported.
func (t orderedCommitTx) Commit(ctx context.Context) error {
	return CommitOrdered(ctx, t.Tx)
}

// OrderedCommitStore is a store whose write transactions implement
// OrderedCommitTx. WaitDurable waits for durability without forcing a flush.
type OrderedCommitStore interface {
	Store
	// CaptureDurability returns the current process-local commit prefix.
	CaptureDurability() DurabilityPosition
	// Sync makes every completed ordered commit durable.
	Sync(ctx context.Context) error
	// WaitDurable waits until every completed ordered commit is durable.
	WaitDurable(ctx context.Context) error
}

// AtomicCommitStore opts into using one physical transaction as a publication
// fence. Commit must synchronously finish the transaction atomically, with the
// durability barrier the store is configured for, and Discard must roll back
// every mutation. The fence is atomicity: a store configured not to sync still
// commits all of a transaction or none of it. A write transaction's reads must
// see the writes of every committed transaction of every process, so a check
// and the write it guards land together. A Commit that fails must not leave
// its writes visible as stored: a later transaction either does not see them
// or fails, until the store is opened again, so a caller that reads back after
// a failed Commit finds a write only when storage holds it. Wrappers that
// defer Commit across calls, and stores that split blocks into another domain,
// must not advertise this capability. In-memory stores can implement it for
// transactional tests. Implementing the capability does not make their data
// process-persistent.
type AtomicCommitStore interface {
	Store
	// SupportsAtomicCommit reports whether the store provides the fence.
	SupportsAtomicCommit() bool
}

// WriterQueueStore reports queued writer demand to a transaction doing
// deferrable work, so it can commit early and release its writer hold.
// The store's admission policy decides the next turn: native s4db uses finite
// foreground cohorts and one shared background slice. Bolt and SQLite serve
// queued foreground writes before writes marked by block.WithBackground.
type WriterQueueStore interface {
	Store
	// WritersWaiting reports whether a write transaction waits to begin.
	WritersWaiting() bool
}

// FreePageStore is a store whose file keeps the pages its deletes free and can
// hand them back to the disk a slice at a time.
type FreePageStore interface {
	Store
	// ReclaimFreePages returns up to pages of the file's free pages to the
	// disk in one write transaction, queued as ctx's write class, and reports
	// how many it returned, how many stay free, and how long it held the
	// writer, its wait for the turn excluded. A file that cannot return pages
	// returns none.
	ReclaimFreePages(ctx context.Context, pages int) (reclaimed, free int64, hold time.Duration, err error)
	// PunchFreePages hands the disk blocks of about pages of the file's free
	// pages back to the file system, holding the writer as ctx's write class
	// without writing. The pages stay free and the file keeps its size, so
	// free counts them still. It returns none once no free page it finds holds
	// blocks, ErrFreePagesBusy when a reader keeps it from punching now, and
	// errors.ErrUnsupported for a file that cannot be punched.
	PunchFreePages(ctx context.Context, pages int) (punched, free int64, hold time.Duration, err error)
}

// ErrFreePagesBusy is returned by PunchFreePages while a reader or a
// checkpoint keeps it from punching. A later call may succeed.
var ErrFreePagesBusy = errors.New("free pages busy")

// FreePageReclaimPace paces a background return of a FreePageStore's free
// pages. The job punches them, which shrinks what the file takes on disk and
// not its size. With Vacuum it then moves pages from the file's end into them
// to cut it off, which is slow while many pages are free. Each slice aims to
// hold the writer for Hold: the job doubles the slice after a hold under half
// of Hold and halves it after one over Hold, between 32 and MaxPages pages.
// MaxPages bounds a slice that lands on cold pages, each moved page costing
// random reads of its parent and pointer map page; a punch slice may pass it by
// the free pages one page lists. After each slice the job rests Rest times as
// long as the slice held the writer, so it holds the writer at most 1/(1+Rest)
// of the time; with YieldToWriters it rests again, Hold at a time, while
// foreground writers queue. Foreground writers take the writer turn before the
// job's next slice either way.
type FreePageReclaimPace struct {
	// Hold is the writer hold each slice aims for.
	Hold time.Duration
	// MaxPages caps the pages one slice moves.
	MaxPages int
	// Rest is the rest after a slice as a multiple of its hold.
	Rest float64
	// YieldToWriters rests again while foreground writers queue.
	YieldToWriters bool
	// Vacuum also cuts free pages off the file's end once none is left to
	// punch.
	Vacuum bool
}

// DefaultFreePageReclaimPace is the pace a reclaim keeps until its owner sets
// another: 25 ms slices, the checkpointer's own bound, of at most 1024 pages,
// each followed by an equal rest, holding the writer at most half the time.
func DefaultFreePageReclaimPace() FreePageReclaimPace {
	return FreePageReclaimPace{Hold: 25 * time.Millisecond, MaxPages: 1024, Rest: 1}
}

// Validate refuses a pace without a positive hold, with fewer than 32 pages
// a slice, or with a negative or non-finite rest.
func (p FreePageReclaimPace) Validate() error {
	switch {
	case p.Hold <= 0:
		return errors.New("free page reclaim pace: hold must be positive")
	case p.MaxPages < 32:
		return errors.New("free page reclaim pace: max pages must be at least 32")
	case !(p.Rest >= 0 && p.Rest <= 1e6):
		return errors.New("free page reclaim pace: rest must be between 0 and 1e6")
	}
	return nil
}

// FreePageReclaimStats reports a background free page reclaim.
type FreePageReclaimStats struct {
	// Running is set while the job runs.
	Running bool
	// Punched counts the pages punched since the volume opened.
	Punched int64
	// Busy counts the punch slices a reader or checkpoint refused.
	Busy int64
	// Reclaimed counts the pages cut off the file since the volume opened.
	Reclaimed int64
	// Free is the free page count the last slice read, -1 before one.
	Free int64
	// Slices counts the slices committed since the volume opened.
	Slices int64
	// Hold sums the writer hold of those slices.
	Hold time.Duration
	// LastHold is the writer hold of the last slice.
	LastHold time.Duration
	// LastPages is the page count the last slice asked for.
	LastPages int64
}

// BoundReadsStore is a store whose write transactions honor WithBoundReads:
// a transaction opened with a marked context fails each read once that
// context ends, whatever context the read carries. RunBackgroundTransaction
// holds the writer only on such a store, since only there a held attempt's
// reads stop at its bound. A wrapper reports what its wrapped store does.
type BoundReadsStore interface {
	Store
	// SupportsBoundReads reports whether the store honors WithBoundReads.
	SupportsBoundReads() bool
}

// ReadOnlyStore is a store that can be opened read-only. A read-only store
// refuses every write transaction, so a component that writes on its own,
// such as an upgrade at open or a background pass, skips that work rather
// than failing on it. Wrappers forward the capability.
type ReadOnlyStore interface {
	Store
	// ReadOnly reports whether the store refuses every write transaction.
	ReadOnly() bool
}

// WriterIsolationStore reports cross-process write serialization and single-
// process write ownership. A store that does not implement this interface
// reports false for both.
type WriterIsolationStore interface {
	Store
	// SerializesWriters reports whether write transactions that read and write
	// a common key are serializable across every process that opens the store.
	SerializesWriters() bool
	// OwnsWriter reports whether at most one process opens this store writable
	// from open to close.
	OwnsWriter() bool
}

// SerializesWriters reports whether store serializes conflicting write
// transactions across every process that opens it.
func SerializesWriters(store Store) bool {
	if s, ok := store.(WriterIsolationStore); ok {
		return s.SerializesWriters()
	}
	return false
}

// OwnsWriter reports whether at most one process opens store writable at a
// time.
func OwnsWriter(store Store) bool {
	if s, ok := store.(WriterIsolationStore); ok {
		return s.OwnsWriter()
	}
	return false
}

// ConcurrentSnapshotsStore is a store whose read-only snapshots never block
// or deadlock concurrent read or write transactions on the same handle or
// goroutine (for example s4db MVCC snapshots, unlike bbolt where nested
// transactions during mmap growth deadlock).
type ConcurrentSnapshotsStore interface {
	Store
	// SupportsConcurrentSnapshots reports whether read-only snapshots may stay
	// open alongside concurrent read and write transactions without deadlock.
	SupportsConcurrentSnapshots() bool
}

// SupportsConcurrentSnapshots reports whether store supports keeping a
// read-only snapshot open alongside concurrent reads and writes without
// deadlock.
func SupportsConcurrentSnapshots(store Store) bool {
	if s, ok := store.(ConcurrentSnapshotsStore); ok {
		return s.SupportsConcurrentSnapshots()
	}
	return false
}
