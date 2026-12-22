package seedflight

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aperturerobotics/util/broadcast"
)

func runConcurrentSeed(t *testing.T, callers int, fetchErr error) ([]error, int32) {
	t.Helper()
	var (
		seed   Seed
		bcast  broadcast.Broadcast
		fetchN atomic.Int32
	)
	gate := make(chan struct{})
	ownerStarted := make(chan struct{})

	fetchFn := func(ctx context.Context) error {
		fetchN.Add(1)
		close(ownerStarted)
		<-gate
		return fetchErr
	}

	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Go(func() {
		errs[0] = seed.Run(t.Context(), &bcast, fetchFn)
	})

	select {
	case <-ownerStarted:
	case <-time.After(time.Second):
		t.Fatal("owner did not enter fetchFn")
	}

	wg.Add(callers - 1)
	for i := 1; i < callers; i++ {
		go func(idx int) {
			defer wg.Done()
			errs[idx] = seed.Run(t.Context(), &bcast, fetchFn)
		}(i)
	}

	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()

	return errs, fetchN.Load()
}

func TestSeedSingleflight(t *testing.T) {
	errs, fetchN := runConcurrentSeed(t, 16, nil)
	if fetchN != 1 {
		t.Fatalf("fetchFn called %d times, want 1", fetchN)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d returned %v, want nil", i, err)
		}
	}
}

func TestSeedSharesError(t *testing.T) {
	wantErr := errors.New("seed failure")
	errs, fetchN := runConcurrentSeed(t, 8, wantErr)
	if fetchN != 1 {
		t.Fatalf("fetchFn called %d times, want 1", fetchN)
	}
	for i, err := range errs {
		if !errors.Is(err, wantErr) {
			t.Fatalf("caller %d returned %v, want %v", i, err, wantErr)
		}
	}
}

func TestSeedReadySkipsFetch(t *testing.T) {
	var (
		seed   Seed
		bcast  broadcast.Broadcast
		fetchN atomic.Int32
	)

	err := seed.RunWhenReady(
		t.Context(),
		&bcast,
		func() bool { return true },
		func(context.Context) error {
			fetchN.Add(1)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("RunWhenReady: %v", err)
	}
	if got := fetchN.Load(); got != 0 {
		t.Fatalf("fetchFn called %d times, want 0", got)
	}
}

func TestSeedSecondPassRefetches(t *testing.T) {
	var (
		seed   Seed
		bcast  broadcast.Broadcast
		fetchN atomic.Int32
	)
	fetchFn := func(ctx context.Context) error {
		fetchN.Add(1)
		return nil
	}

	for range 3 {
		if err := seed.Run(t.Context(), &bcast, fetchFn); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	if got := fetchN.Load(); got != 3 {
		t.Fatalf("fetchFn called %d times, want 3", got)
	}
}

func TestSeedWaiterContextCanceled(t *testing.T) {
	var (
		seed   Seed
		bcast  broadcast.Broadcast
		fetchN atomic.Int32
	)
	gate := make(chan struct{})
	ownerStarted := make(chan struct{})

	fetchFn := func(ctx context.Context) error {
		fetchN.Add(1)
		close(ownerStarted)
		<-gate
		return nil
	}

	ownerDone := make(chan error, 1)
	go func() { ownerDone <- seed.Run(t.Context(), &bcast, fetchFn) }()

	select {
	case <-ownerStarted:
	case <-time.After(time.Second):
		t.Fatal("owner did not enter fetchFn")
	}

	waiterCtx, waiterCancel := context.WithCancel(t.Context())
	waiterDone := make(chan error, 1)
	go func() { waiterDone <- seed.Run(waiterCtx, &bcast, fetchFn) }()

	time.Sleep(20 * time.Millisecond)
	waiterCancel()

	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not return after cancel")
	}

	close(gate)
	if err := <-ownerDone; err != nil {
		t.Fatalf("owner returned %v, want nil", err)
	}
	if got := fetchN.Load(); got != 1 {
		t.Fatalf("fetchFn called %d times, want 1", got)
	}
}

// TestSeedWaiterOutlivesCanceledOwner proves a waiter fetches itself when the
// caller it waited on gave up.
func TestSeedWaiterOutlivesCanceledOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start a fetch that only its caller's cancellation ends.
		var seed Seed
		var bcast broadcast.Broadcast
		ownerCtx, cancel := context.WithCancel(t.Context())
		go func() {
			_ = seed.Run(ownerCtx, &bcast, func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		synctest.Wait()

		// Join it, then cancel its caller.
		var fetched bool
		done := make(chan error, 1)
		go func() {
			done <- seed.Run(t.Context(), &bcast, func(context.Context) error {
				fetched = true
				return nil
			})
		}()
		synctest.Wait()
		cancel()
		if err := <-done; err != nil || !fetched {
			t.Fatalf("waiter error = %v, fetched = %v", err, fetched)
		}
	})
}
