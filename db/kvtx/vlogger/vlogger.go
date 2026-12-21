package kvtx_vlogger

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
)

// VLoggerStore wraps a KVTx store to verbosely log all operations.
type VLoggerStore struct {
	kvtx.Store
	le    *logrus.Entry
	txInc atomic.Uint64
}

// NewVLogger constructs a new VLoggerStore wrapping store.
func NewVLogger(le *logrus.Entry, store kvtx.Store) *VLoggerStore {
	return &VLoggerStore{le: le, Store: store}
}

// Unwrap returns the underlying store.
func (l *VLoggerStore) Unwrap() kvtx.Store {
	return l.Store
}

// NewTransaction returns a new transaction against the store.
// Indicate write if the transaction will not be read-only.
// Always call Discard() after the caller is done with the transaction.
func (l *VLoggerStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Open the underlying transaction with a distinct verbose log identifier.
	txid := l.txInc.Add(1)
	le := l.le.WithField("kvtx-vlogger-txid", txid)
	le.Debugf("NewTransaction(%v)", write)
	ntx, err := l.Store.NewTransaction(ctx, write)
	if err != nil {
		le.WithError(err).Warnf("NewTransaction(%v) => error", write)
		return nil, err
	}
	le.Debugf("NewTransaction(%v) => success", write)
	return NewTx(le, ntx), nil
}

// SupportsAtomicCommit reports whether the wrapped store commits atomically.
func (l *VLoggerStore) SupportsAtomicCommit() bool {
	s, ok := l.Store.(kvtx.AtomicCommitStore)
	return ok && s.SupportsAtomicCommit()
}

// SupportsBoundReads reports whether the wrapped store honors
// kvtx.WithBoundReads.
func (l *VLoggerStore) SupportsBoundReads() bool {
	s, ok := l.Store.(kvtx.BoundReadsStore)
	return ok && s.SupportsBoundReads()
}

// WritersWaiting reports whether a writer waits on the wrapped store.
func (l *VLoggerStore) WritersWaiting() bool {
	s, ok := l.Store.(kvtx.WriterQueueStore)
	return ok && s.WritersWaiting()
}

// ReclaimFreePages forwards FreePageStore to the wrapped store, refusing when
// it cannot return pages.
func (l *VLoggerStore) ReclaimFreePages(ctx context.Context, pages int) (reclaimed, free int64, hold time.Duration, err error) {
	s, ok := l.Store.(kvtx.FreePageStore)
	if !ok {
		return 0, 0, 0, errors.New("vlogger: the wrapped store cannot return free pages")
	}
	return s.ReclaimFreePages(ctx, pages)
}

// PunchFreePages forwards FreePageStore to the wrapped store, refusing when it
// has no free pages to punch.
func (l *VLoggerStore) PunchFreePages(ctx context.Context, pages int) (punched, free int64, hold time.Duration, err error) {
	s, ok := l.Store.(kvtx.FreePageStore)
	if !ok {
		return 0, 0, 0, errors.New("vlogger: the wrapped store cannot punch free pages")
	}
	return s.PunchFreePages(ctx, pages)
}

// SerializesWriters forwards WriterIsolationStore to the wrapped store.
func (l *VLoggerStore) SerializesWriters() bool {
	return kvtx.SerializesWriters(l.Store)
}

// OwnsWriter forwards WriterIsolationStore to the wrapped store.
func (l *VLoggerStore) OwnsWriter() bool {
	return kvtx.OwnsWriter(l.Store)
}

// ReadOnly reports whether the wrapped store refuses every write.
func (l *VLoggerStore) ReadOnly() bool {
	s, ok := l.Store.(kvtx.ReadOnlyStore)
	return ok && s.ReadOnly()
}

// Sync makes the wrapped store's ordered commits durable. Other stores complete
// every commit durably and have no outstanding prefix.
func (l *VLoggerStore) Sync(ctx context.Context) error {
	if store, ok := l.Store.(kvtx.OrderedCommitStore); ok {
		return store.Sync(ctx)
	}
	return nil
}

// WaitDurable waits for the wrapped store's current prefix without forcing it.
func (l *VLoggerStore) WaitDurable(ctx context.Context) error {
	return l.CaptureDurability().Wait(ctx)
}

// CaptureDurability preserves the backing store's exact fixed prefix.
func (l *VLoggerStore) CaptureDurability() kvtx.DurabilityPosition {
	if store, ok := l.Store.(kvtx.OrderedCommitStore); ok {
		return store.CaptureDurability()
	}
	return kvtx.DurabilityPosition{}
}

// _ is a type assertion
var (
	_ kvtx.WriterQueueStore = (*VLoggerStore)(nil)
	_ kvtx.FreePageStore    = (*VLoggerStore)(nil)
	_ kvtx.ReadOnlyStore    = (*VLoggerStore)(nil)
)
