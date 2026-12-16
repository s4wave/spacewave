package packcache

import (
	"context"
	"errors"
	"testing"
)

// TestReadyWaitsForTheLoad checks that Ready on a loading cache returns ctx's
// cause, returns nil once the load settles, and returns ErrUnavailable after
// Close, while Get misses before the load without waiting.
func TestReadyWaitsForTheLoad(t *testing.T) {
	// A cache still loading: Get misses at once and Ready waits on ctx.
	loading := &Cache{}
	if _, found, err := loading.Get([]byte("key")); found || err != nil {
		t.Fatalf("Get while loading = %v, %v, want a miss", found, err)
	}
	cause := errors.New("startup gave up")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	if err := loading.Ready(ctx); !errors.Is(err, cause) {
		t.Fatalf("Ready while loading = %v, want the cause", err)
	}

	// Settling the load wakes a waiting Ready with nil.
	waited := make(chan error, 1)
	go func() { waited <- loading.Ready(t.Context()) }()
	loading.settle(stateReady, nil)
	if err := <-waited; err != nil {
		t.Fatalf("Ready after the load = %v, want nil", err)
	}

	// A loaded cache reports ErrUnavailable once closed.
	c := openReady(t, t.TempDir(), Options{})
	c.Close()
	if err := c.Ready(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Ready after Close = %v, want ErrUnavailable", err)
	}
}
