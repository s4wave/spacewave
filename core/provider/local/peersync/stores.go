package peersync

import (
	"context"
	"maps"

	"github.com/s4wave/spacewave/db/block"
)

// Status is how ready the peers are to serve the account's blocks.
type Status uint8

const (
	// StatusStarting is a generation that has not started its first objects yet,
	// or an account that has not decided whether it needs P2P sync. A peer may
	// hold a block that no other source has.
	StatusStarting Status = iota
	// StatusRunning is a running generation. It has a store for each bucket a
	// peer may serve.
	StatusRunning
	// StatusNotNeeded is an account without a paired Device, another Session or
	// a shared Space, so no peer holds its blocks.
	StatusNotNeeded
)

// view is what a block read needs of the sync. It never changes once published,
// so a read takes no lock.
type view struct {
	// stores indexes the peers' stores by bucket ID.
	stores map[string]block.StoreOps
	// status is the readiness of the stores.
	status Status
}

// Store returns the store that reads the bucket from peers, or nil. It takes no
// lock.
func (s *Sync) Store(bucketID string) block.StoreOps {
	return s.view.Load().stores[bucketID]
}

// Status returns how ready the peers are. It takes no lock.
func (s *Sync) Status() Status {
	return s.view.Load().status
}

// WaitStore waits for a store that reads the bucket from peers. It returns nil
// when ctx ends or the account needs no P2P sync.
func (s *Sync) WaitStore(ctx context.Context, bucketID string) block.StoreOps {
	for {
		// Read the view with the channel that announces the next one.
		var v *view
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			v, wait = s.view.Load(), getWaitCh()
		})
		if store := v.stores[bucketID]; store != nil {
			return store
		}
		if v.status == StatusNotNeeded {
			return nil
		}

		// Wait for the next change.
		select {
		case <-ctx.Done():
			return nil
		case <-wait:
		}
	}
}

// WaitNotNeeded waits until the sync's status reads StatusNotNeeded, or returns
// ctx.Err() when ctx ends first.
func (s *Sync) WaitNotNeeded(ctx context.Context) error {
	for {
		// Read the status and capture the next wake under one lock hold.
		var status Status
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			status, wait = s.view.Load().status, getWaitCh()
		})
		if status == StatusNotNeeded {
			return nil
		}

		// Wait for the next change.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// RecordNotNeeded records that no peer holds the account's blocks, until the
// next Start. It reports false, recording nothing, when a generation is
// current, such as one a pairing started meanwhile.
func (s *Sync) RecordNotNeeded() bool {
	var recorded bool
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.cur != nil {
			return
		}
		recorded = true
		if !s.notNeeded {
			s.notNeeded = true
			s.publishLocked()
			broadcast()
		}
	})
	return recorded
}

// served is one mount's reads for the peers. Its address identifies the mount.
type served struct {
	// reads serves the peers' requests.
	reads block.StoreOps
}

// Serve answers the peers' requests for the bucket with reads until release. A
// later Serve of the bucket replaces it.
func (s *Sync) Serve(bucketID string, reads block.StoreOps) (release func()) {
	// Publish the reads.
	mount := &served{reads: reads}
	s.serveMtx.Lock()
	s.serve[bucketID] = mount
	s.serveMtx.Unlock()

	// Withdraw them unless another mount replaced them.
	return func() {
		s.serveMtx.Lock()
		defer s.serveMtx.Unlock()
		if s.serve[bucketID] == mount {
			delete(s.serve, bucketID)
		}
	}
}

// servedReads returns the reads that answer the peers' requests for the bucket,
// or nil while its store is not mounted.
func (s *Sync) servedReads(bucketID string) block.StoreOps {
	s.serveMtx.RLock()
	defer s.serveMtx.RUnlock()
	if mount := s.serve[bucketID]; mount != nil {
		return mount.reads
	}
	return nil
}

// publishLocked publishes the view of the current generation. The caller holds
// bcast.
func (s *Sync) publishLocked() {
	v := &view{}
	switch {
	case s.cur != nil:
		v.stores = maps.Clone(s.cur.stores)
		if s.cur.phase == phaseRunning {
			v.status = StatusRunning
		}
	case s.notNeeded:
		v.status = StatusNotNeeded
	}
	s.view.Store(v)
}
