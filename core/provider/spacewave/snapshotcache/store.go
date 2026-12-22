// Package snapshotcache caches snapshots read from the cloud, one per key.
package snapshotcache

import (
	"context"
	"sync"

	"github.com/aperturerobotics/util/refcount"
)

// Fetch reads the snapshot of key from the cloud. It returns a snapshot or an
// error, never neither. It runs for each fetch, so it resolves the client it
// signs with itself rather than holding one that a lock may since have revoked.
type Fetch[T any] func(ctx context.Context, key string) (*T, error)

// Store caches the last snapshot of each key until it is invalidated. Callers
// that ask for one key at the same time share its fetch.
type Store[T any] struct {
	// fetch reads one snapshot from the cloud.
	fetch Fetch[T]
	// opts sets how a failed fetch is retried.
	opts *refcount.Options

	// mtx guards entries.
	mtx sync.Mutex
	// entries holds the cached snapshot, or the fetch in progress, of each key.
	entries map[string]*refcount.RefCount[*T]
}

// NewStore builds a store of the snapshots fetch reads.
func NewStore[T any](opts *refcount.Options, fetch Fetch[T]) *Store[T] {
	return &Store[T]{fetch: fetch, opts: opts, entries: make(map[string]*refcount.RefCount[*T])}
}

// Get returns the snapshot of key, fetching it when none is cached. Every
// caller gets the same snapshot, so a caller clones what it hands out.
func (s *Store[T]) Get(ctx context.Context, key string) (*T, error) {
	snap, release, err := s.entry(key).Resolve(ctx)
	if err != nil {
		return nil, err
	}
	release()
	return snap, nil
}

// Invalidate drops the snapshot of key, so its next read fetches it again. A
// fetch in progress starts over. A nil store holds nothing to drop.
func (s *Store[T]) Invalidate(key string) {
	if s == nil {
		return
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if entry := s.entries[key]; entry != nil {
		entry.Invalidate()
	}
}

// InvalidateAll drops every snapshot, as Invalidate does for one.
func (s *Store[T]) InvalidateAll() {
	if s == nil {
		return
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for _, entry := range s.entries {
		entry.Invalidate()
	}
}

// entry returns the cache entry of key, creating it on first use. It keeps its
// snapshot while nothing reads it.
func (s *Store[T]) entry(key string) *refcount.RefCount[*T] {
	// Create the entry under the lock, so callers of one key share it.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	entry := s.entries[key]
	if entry == nil {
		entry = refcount.NewRefCountWithOptions(
			context.Background(), true, nil, nil,
			func(ctx context.Context, _ func()) (*T, func(), error) {
				snap, err := s.fetch(ctx, key)
				return snap, nil, err
			},
			s.opts,
		)
		s.entries[key] = entry
	}
	return entry
}
