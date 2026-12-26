package plugin_host_web

import (
	"context"
	"sync"
)

// workerTurns admits one plugin execution at a time for each worker ID. The
// worker ID routes the worker's host calls, so two executions that share one
// would serve each other's calls. The zero value is ready to use.
type workerTurns struct {
	mtx sync.Mutex
	// held maps each worker ID in use to a channel closed on its release.
	held map[string]chan struct{}
}

// acquire waits until no execution holds workerID, then holds it until the
// caller calls the returned release function once. It returns ctx.Err() if ctx
// ends first.
func (t *workerTurns) acquire(ctx context.Context, workerID string) (func(), error) {
	for {
		// Take the worker ID when no execution holds it.
		t.mtx.Lock()
		held, busy := t.held[workerID]
		if !busy {
			if t.held == nil {
				t.held = make(map[string]chan struct{})
			}
			released := make(chan struct{})
			t.held[workerID] = released
			t.mtx.Unlock()
			return func() {
				t.mtx.Lock()
				delete(t.held, workerID)
				t.mtx.Unlock()
				close(released)
			}, nil
		}
		t.mtx.Unlock()

		// Wait for the holder, then compete for the worker ID again.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-held:
		}
	}
}
