//go:build !js

package resource_world_test

import (
	"context"
	"strings"
	"testing"
	"time"

	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
)

// TestReadScopedWaitEndsWithLease checks that a call waiting for the target's
// engine, as while the target Space replaces it, ends with the lease.
func TestReadScopedWaitEndsWithLease(t *testing.T) {
	// Open a view on an engine that never resolves.
	resolving := make(chan struct{}, 1)
	target := world.NewRefCountEngine(t.Context(), true, func(ctx context.Context, _ func()) (*world.Engine, func(), error) {
		resolving <- struct{}{}
		<-ctx.Done()
		return nil, nil, context.Cause(ctx)
	})
	defer target.ClearContext()
	leaseCtx, endLease := context.WithCancelCause(t.Context())
	defer endLease(nil)
	view := resource_world.NewReadScopedEngine(leaseCtx, target, nil)

	// Start each call that needs the engine.
	calls := map[string]func(context.Context) error{
		"transaction": func(ctx context.Context) error {
			_, err := view.NewTransaction(ctx, false)
			return err
		},
		"seqno": func(ctx context.Context) error {
			_, err := view.GetSeqno(ctx)
			return err
		},
		"author": func(ctx context.Context) error {
			_, _, err := view.OperationAuthor(ctx)
			return err
		},
	}
	type result struct {
		name string
		err  error
	}
	results := make(chan result, len(calls))
	for name, call := range calls {
		go func() { results <- result{name, call(t.Context())} }()
	}
	<-resolving

	// End the lease.
	endLease(s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, "lease revoked"))
	deadline := time.After(5 * time.Second)
	for range calls {
		select {
		case res := <-results:
			if res.err == nil || !strings.Contains(res.err.Error(), s4wave_space_bridge.ErrCodeRevoked) {
				t.Errorf("%s ended with %v, want %s", res.name, res.err, s4wave_space_bridge.ErrCodeRevoked)
			}
		case <-deadline:
			t.Fatal("a call outlived its lease")
		}
	}
}
