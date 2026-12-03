package kvtx

import (
	"context"
	"reflect"
)

// StoreExtensions are the optional interfaces a Store may implement beyond
// Store, which callers find by type assertion. A Store that wraps another
// implements each one the wrapped Store implements, forwarding to it, since a
// caller asserting it on the wrapper otherwise loses the behavior silently.
// kvtest.RequireForwards checks a wrapper against this list, so list each new
// optional Store interface here.
var StoreExtensions = []reflect.Type{
	reflect.TypeFor[CoordinationRefreshStore](),
	reflect.TypeFor[WatchStore](),
	reflect.TypeFor[BoundedWatchStore](),
	reflect.TypeFor[OrderedCommitStore](),
	reflect.TypeFor[AtomicCommitStore](),
	reflect.TypeFor[WriterQueueStore](),
	reflect.TypeFor[BoundReadsStore](),
	reflect.TypeFor[ReadOnlyStore](),
}

// TxExtensions are the optional interfaces a Tx may implement beyond Tx, as
// StoreExtensions describes for a Store.
var TxExtensions = []reflect.Type{
	reflect.TypeFor[OrderedCommitTx](),
	reflect.TypeFor[AtCommitTxOps](),
	reflect.TypeFor[BatchTxOps](),
	reflect.TypeFor[BatchExistsTxOps](),
	reflect.TypeFor[WriteBatchTxOps](),
	reflect.TypeFor[PrefetchTxOps](),
	reflect.TypeFor[BlockTxOps](),
}

// IteratorExtensions are the optional interfaces an Iterator may implement
// beyond Iterator, as StoreExtensions describes for a Store.
var IteratorExtensions = []reflect.Type{
	reflect.TypeFor[DeletedIterator](),
	reflect.TypeFor[BlockIterator](),
}

// ForwardStore answers each optional Store query from the Store it wraps,
// reporting the behavior that Store has and the plain behavior otherwise. A
// Store wrapper embeds it and overrides NewTransaction, so a new optional
// Store interface needs a forward here only. It reports OrderedCommitStore
// over any store: over one without ordered commits, CommitOrdered falls back
// to a full Commit, so no prefix is outstanding for Sync to flush.
type ForwardStore struct {
	// Store is the wrapped store.
	Store
}

// RefreshForCoordinationLock refreshes the wrapped store when it can.
func (f ForwardStore) RefreshForCoordinationLock() error {
	if s, ok := f.Store.(CoordinationRefreshStore); ok {
		return s.RefreshForCoordinationLock()
	}
	return nil
}

// SupportsAtomicCommit reports whether the wrapped store commits atomically.
func (f ForwardStore) SupportsAtomicCommit() bool {
	s, ok := f.Store.(AtomicCommitStore)
	return ok && s.SupportsAtomicCommit()
}

// SupportsBoundReads reports whether the wrapped store honors WithBoundReads.
func (f ForwardStore) SupportsBoundReads() bool {
	s, ok := f.Store.(BoundReadsStore)
	return ok && s.SupportsBoundReads()
}

// WritersWaiting reports whether a writer waits on the wrapped store.
func (f ForwardStore) WritersWaiting() bool {
	s, ok := f.Store.(WriterQueueStore)
	return ok && s.WritersWaiting()
}

// ReadOnly reports whether the wrapped store refuses every write.
func (f ForwardStore) ReadOnly() bool {
	s, ok := f.Store.(ReadOnlyStore)
	return ok && s.ReadOnly()
}

// Sync makes the wrapped store's ordered commits durable. Another store
// completes every commit durably and has no outstanding prefix.
func (f ForwardStore) Sync(ctx context.Context) error {
	if s, ok := f.Store.(OrderedCommitStore); ok {
		return s.Sync(ctx)
	}
	return nil
}

// WaitDurable waits for the wrapped store's current prefix without forcing
// it.
func (f ForwardStore) WaitDurable(ctx context.Context) error {
	return f.CaptureDurability().Wait(ctx)
}

// CaptureDurability returns the wrapped store's commit prefix, or the zero
// position, already durable, for a store without ordered commits.
func (f ForwardStore) CaptureDurability() DurabilityPosition {
	if s, ok := f.Store.(OrderedCommitStore); ok {
		return s.CaptureDurability()
	}
	return DurabilityPosition{}
}

// _ is a type assertion
var (
	_ CoordinationRefreshStore = ForwardStore{}
	_ OrderedCommitStore       = ForwardStore{}
	_ AtomicCommitStore        = ForwardStore{}
	_ WriterQueueStore         = ForwardStore{}
	_ BoundReadsStore          = ForwardStore{}
	_ ReadOnlyStore            = ForwardStore{}
)
