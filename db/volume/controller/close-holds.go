package volume_controller

import (
	"sync"

	"github.com/s4wave/spacewave/db/volume"
)

// closeDelegator is implemented by a volume that views storage another
// controller closes. Its own Close releases nothing, so its controller neither
// waits for holders nor tells them to finish, and they outlive it.
type closeDelegator interface {
	// DelegatesClose marks the volume as a view of storage it does not close.
	DelegatesClose()
}

// closeHolds orders the close of one Volume after the last work of its holders.
//
// Every hold is taken before closing closes, so drain waits for a fixed set of
// holders, each of which closing has told to finish.
type closeHolds struct {
	// closing closes when drain starts.
	closing chan struct{}
	// holders counts the holds not yet released.
	holders sync.WaitGroup
	// mtx guards draining and orders each new hold before drain waits.
	mtx sync.Mutex
	// draining refuses new holds.
	draining bool
}

// newCloseHolds constructs the holds of an open Volume.
func newCloseHolds() *closeHolds {
	return &closeHolds{closing: make(chan struct{})}
}

// hold implements block.CloseHolder for the Volume.
func (h *closeHolds) hold() (<-chan struct{}, func(), error) {
	// Refuse a hold that drain would not wait for.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if h.draining {
		return nil, nil, volume.ErrVolumeClosed
	}

	// Count the hold until its first release.
	h.holders.Add(1)
	return h.closing, sync.OnceFunc(h.holders.Done), nil
}

// drain refuses new holds, tells the holders to finish and waits for them. The
// controller calls it before it closes the Volume. A later call only waits.
func (h *closeHolds) drain() {
	// Refuse new holds and tell the current holders to finish.
	h.mtx.Lock()
	if !h.draining {
		h.draining = true
		close(h.closing)
	}
	h.mtx.Unlock()

	// Wait for every holder to release.
	h.holders.Wait()
}
