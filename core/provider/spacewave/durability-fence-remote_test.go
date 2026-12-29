package provider_spacewave

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/block"
)

// durabilityFailingRemoteStore wraps a block.StoreOps and fails writes while
// failErr is set, for testing BYO writeback durability fence error handling.
type durabilityFailingRemoteStore struct {
	block.StoreOps
	// mtx guards failErr.
	mtx sync.Mutex
	// failErr is returned by PutBlock and PutBlockBatch while non-nil.
	failErr error
}

// setError sets the error returned by subsequent remote writes.
func (s *durabilityFailingRemoteStore) setError(err error) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.failErr = err
}

// currentError returns the injected remote write error, if any.
func (s *durabilityFailingRemoteStore) currentError() error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.failErr
}

// PutBlock fails when an injected write error is active, otherwise forwards.
func (s *durabilityFailingRemoteStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	if err := s.currentError(); err != nil {
		return nil, false, err
	}
	return s.StoreOps.PutBlock(ctx, data, opts)
}

// PutBlockBatch fails when an injected write error is active, otherwise forwards.
func (s *durabilityFailingRemoteStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if err := s.currentError(); err != nil {
		return nil, err
	}
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// _ is a type assertion
var _ block.StoreOps = (*durabilityFailingRemoteStore)(nil)
