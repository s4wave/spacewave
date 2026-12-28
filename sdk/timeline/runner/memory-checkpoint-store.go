package s4wave_timeline_runner

import (
	"context"
	"sync"
)

// MemoryCheckpointStore is an in-memory CheckpointStore for deterministic unit
// tests and restart-recovery simulations.
type MemoryCheckpointStore struct {
	// mtx guards checkpoint.
	mtx sync.Mutex
	// checkpoint holds the latest persisted RunCheckpoint clone.
	checkpoint *RunCheckpoint
}

// NewMemoryCheckpointStore constructs an empty MemoryCheckpointStore.
func NewMemoryCheckpointStore() *MemoryCheckpointStore {
	return &MemoryCheckpointStore{}
}

// LoadCheckpoint returns a clone of the latest saved RunCheckpoint, or nil if
// none has been saved yet.
func (s *MemoryCheckpointStore) LoadCheckpoint(_ context.Context) (*RunCheckpoint, error) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.checkpoint == nil {
		return nil, nil
	}
	return s.checkpoint.CloneVT(), nil
}

// SaveCheckpoint replaces the stored RunCheckpoint with a clone of cp.
func (s *MemoryCheckpointStore) SaveCheckpoint(_ context.Context, cp *RunCheckpoint) error {
	// Store nil or a deep clone under s.mtx so callers cannot alias stored state.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if cp == nil {
		s.checkpoint = nil
		return nil
	}
	s.checkpoint = cp.CloneVT()
	return nil
}

// _ is a type assertion.
var _ CheckpointStore = (*MemoryCheckpointStore)(nil)
