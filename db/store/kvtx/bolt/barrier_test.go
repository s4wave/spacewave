//go:build !js && !wasip1

package store_kvtx_bolt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bdb "github.com/aperturerobotics/bbolt"
	bdberrors "github.com/aperturerobotics/bbolt/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// reopenedStore is a store on a file a first store wrote, so bolt reads its
// freelist from disk when it opens and fsyncs the file in its first write
// Begin.
type reopenedStore struct {
	*Store
	// file is the data file bolt opened.
	file *os.File
	// barriers counts calls of the hook the test set, when it set one.
	barriers atomic.Int32
}

// openReopened writes a file with one store and opens it again, with hook as
// the caller's OrderWrites hook when set.
func openReopened(t *testing.T, hook func(sync func() error) error) *reopenedStore {
	t.Helper()

	// Write a file and close it, leaving a freelist on disk.
	path := filepath.Join(t.TempDir(), "barrier.db")
	first, err := Open(path, 0o600, &bdb.Options{Timeout: time.Second}, []byte("barrier"))
	if err != nil {
		t.Fatal(err)
	}
	commitTestKey(t, first, "seed", false)
	commitTestKey(t, first, "seed2", false)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// Open it again, keeping the file bolt opens and counting the hook.
	r := &reopenedStore{}
	opts := &bdb.Options{
		Timeout: time.Second,
		OpenFile: func(name string, flag int, perm os.FileMode) (*os.File, error) {
			f, err := os.OpenFile(name, flag, perm)
			r.file = f
			return f, err
		},
	}
	if hook != nil {
		opts.OrderWrites = func(sync func() error) error {
			r.barriers.Add(1)
			return hook(sync)
		}
	}
	r.Store, err = Open(path, 0o600, opts, []byte("barrier"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// holdFlush takes the store's flush lock the way a flush does until release is
// closed, and returns once it holds it.
func holdFlush(t *testing.T, s *Store) (release func()) {
	t.Helper()

	// Run a flush that holds the lock until the test ends it.
	entered, done, gate := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = s.flusher.Flushing(func() error {
			close(entered)
			<-gate
			return nil
		}, nil)
	}()
	<-entered
	return func() {
		close(gate)
		<-done
	}
}

// beginInBackground opens a write transaction in a goroutine and sends its
// result.
func beginInBackground(s *Store) <-chan error {
	done := make(chan error, 1)
	go func() {
		tx, err := s.NewTransaction(context.Background(), true)
		if err == nil {
			tx.Discard()
		}
		done <- err
	}()
	return done
}

// TestBoltBeginBarrierWaitsForFlush holds the store's flush lock the way a
// deadline flush does and opens a write transaction. The Begin's barrier fsync
// must wait for the lock, and the Begin must finish once the flush ends, and
// the transaction after it must commit, so the barrier does not deadlock
// against the commit that takes the flush lock.
func TestBoltBeginBarrierWaitsForFlush(t *testing.T) {
	// Hold the flush lock, then Begin, whose barrier is due after the open.
	s := openReopened(t, nil)
	release := holdFlush(t, s.Store)
	began := beginInBackground(s.Store)
	select {
	case err := <-began:
		release()
		t.Fatalf("write Begin ran its barrier beside a flush: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	// End the flush: the Begin finishes, and a commit follows.
	release()
	select {
	case err := <-began:
		if err != nil {
			t.Fatalf("write Begin after the flush: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("write Begin did not finish after the flush ended")
	}
	commitTestKey(t, s.Store, "after", false)
}

// TestBoltBeginBarrierRunsCallerHookInFlush sets OrderWrites on the options
// Open takes, and checks that Open wraps it: the caller's hook runs once, inside
// the flush lock, with bolt's barrier, and the options are unchanged.
func TestBoltBeginBarrierRunsCallerHookInFlush(t *testing.T) {
	// Open with a hook that runs the barrier.
	s := openReopened(t, func(sync func() error) error { return sync() })

	// Begin beside a held flush: the hook waits for the lock.
	release := holdFlush(t, s.Store)
	began := beginInBackground(s.Store)
	select {
	case <-began:
		release()
		t.Fatal("write Begin finished beside a flush")
	case <-time.After(200 * time.Millisecond):
	}
	if n := s.barriers.Load(); n != 0 {
		release()
		t.Fatalf("the hook ran %d times outside the flush lock", n)
	}

	// The hook runs once the flush ends, once only: a later Begin needs no
	// barrier.
	release()
	if err := <-began; err != nil {
		t.Fatal(err)
	}
	commitTestKey(t, s.Store, "after", false)
	if n := s.barriers.Load(); n != 1 {
		t.Fatalf("the hook ran %d times, want 1", n)
	}
}

// TestBoltBeginBarrierBesideFlushesAndCommits reopens a file repeatedly and
// races the barrier of its first Begin against deadline style flushes and
// commits of other goroutines. It must finish, since the Begin and the commit
// both take bolt's writer lock and then the flush lock.
func TestBoltBeginBarrierBesideFlushesAndCommits(t *testing.T) {
	for range 10 {
		// Race an ordered commit, a full commit and an explicit flush.
		s := openReopened(t, nil)
		var wg sync.WaitGroup
		wg.Go(func() { commitTestKey(t, s.Store, "ordered", true) })
		wg.Go(func() { commitTestKey(t, s.Store, "full", false) })
		wg.Go(func() {
			s.flusher.Ordered()
			_ = s.Sync(context.Background())
		})
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("the barrier, a commit and a flush deadlocked")
		}
	}
}

// TestBoltBeginBarrierRefusedWhenFailed fails the store and begins a write
// transaction. The Begin must return the failure without running the barrier
// or the caller's hook, and release bolt's writer lock.
func TestBoltBeginBarrierRefusedWhenFailed(t *testing.T) {
	// Fail the store before any write Begin.
	s := openReopened(t, func(sync func() error) error { return sync() })
	cause := errors.New("earlier flush failure")
	_ = s.flusher.Fail(cause)

	// Begin refuses with the first failure alone.
	first := s.flusher.Failed()
	txn, err := s.beginWrite()
	if err == nil {
		_ = txn.Rollback()
		t.Fatal("write Begin on a failed store returned no error")
	}
	if !errors.Is(err, kvtx.ErrFlushFailed) || !errors.Is(err, cause) || err.Error() != first.Error() {
		t.Fatalf("write Begin on a failed store returned %v, want %v", err, first)
	}
	if n := s.barriers.Load(); n != 0 {
		t.Fatalf("the hook ran %d times on a failed store", n)
	}

	// Bolt's writer lock is free: another Begin refuses at once too.
	again := make(chan error, 1)
	go func() {
		txn, err := s.beginWrite()
		if err == nil {
			_ = txn.Rollback()
		}
		again <- err
	}()
	select {
	case err := <-again:
		if !errors.Is(err, kvtx.ErrFlushFailed) {
			t.Fatalf("second write Begin returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the refused Begin kept bolt's writer lock")
	}
}

// TestBoltFailedBeginBarrierStopsStore fails the barrier fsync of the first
// write Begin, as bolt reports it: an error wrapping ErrSyncFailed that the
// OrderWrites hook returns, since a test cannot make the fsync of a file bolt
// opened fail. The store must record the failure inside the flush lock, before
// a flush queued behind the Begin runs, refuse every later transaction and
// flush, and keep an ordered commit counted before it not durable.
func TestBoltFailedBeginBarrierStopsStore(t *testing.T) {
	// Fail the barrier once a flush waits on the flush lock behind it.
	queued := make(chan struct{})
	s := openReopened(t, func(func() error) error {
		close(queued)
		time.Sleep(100 * time.Millisecond)
		return fmt.Errorf("%w: order writes: %w", bdberrors.ErrSyncFailed, errSyncFault)
	})
	s.flusher.Ordered()

	// Queue a flush behind the Begin's barrier.
	var flushRan atomic.Bool
	flushed := make(chan error, 1)
	began := beginInBackground(s.Store)
	<-queued
	go func() {
		flushed <- s.flusher.Flushing(func() error {
			flushRan.Store(true)
			return nil
		}, nil)
	}()

	// The Begin fails with the sync failure, and the flush behind it is
	// refused without running, so it cannot report the lost pages durable.
	err := <-began
	if !errors.Is(err, bdberrors.ErrSyncFailed) || !errors.Is(err, kvtx.ErrFlushFailed) || !errors.Is(err, errSyncFault) {
		t.Fatalf("write Begin with a failed barrier returned %v", err)
	}
	if err := <-flushed; !errors.Is(err, kvtx.ErrFlushFailed) || flushRan.Load() {
		t.Fatalf("flush behind a failed barrier returned %v, ran %v", err, flushRan.Load())
	}

	// Every later transaction and flush refuses, and nothing is durable.
	for _, write := range []bool{true, false} {
		if _, err := s.NewTransaction(context.Background(), write); !errors.Is(err, kvtx.ErrFlushFailed) {
			t.Fatalf("transaction (write %v) after a failed barrier returned %v", write, err)
		}
	}
	if err := s.Sync(context.Background()); !errors.Is(err, kvtx.ErrFlushFailed) {
		t.Fatalf("Sync after a failed barrier returned %v", err)
	}
	if err := s.WaitDurable(context.Background()); !errors.Is(err, kvtx.ErrFlushFailed) {
		t.Fatalf("WaitDurable after a failed barrier returned %v", err)
	}
	if !s.flusher.Pending() {
		t.Fatal("an ordered commit was marked durable after the barrier failed")
	}
}
