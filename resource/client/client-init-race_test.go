package resource_client

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/resource"
)

// TestNewClientConcurrentCancelDuringInit proves NewClient has no data race or
// nil-pointer dereference when the control queue retires concurrently with
// client initialization.
func TestNewClientConcurrentCancelDuringInit(t *testing.T) {
	// Exercise concurrent context cancellation right after Init is written
	// across repeated generations so the race detector observes every ordering.
	const iterations = 64
	for range iterations {
		svc := &mockResourceService{}
		genCtx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		svc.onControl = func(req *resource.ResourceClientRequest) {
			if req.GetInit() != nil {
				wg.Go(cancel)
			}
		}

		// Construct the client while the control queue races to retire on cancel.
		client, err := NewClient(genCtx, svc)
		wg.Wait()
		if err != nil {
			continue
		}

		// A client that completed Init before cancel must still drain cleanly.
		client.Release()
		select {
		case <-client.done:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for client generation to drain after concurrent init cancel")
		}
	}
}
