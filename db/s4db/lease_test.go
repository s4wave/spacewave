package s4db

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// leaseGateStorage wraps a real storage to observe and gate unlock and close
// calls during lease tests.
type leaseGateStorage struct {
	storage

	gateOff     int64
	unlockEnter chan struct{}
	unlockAllow chan struct{}
	unlockErr   error
	unlockCalls atomic.Int64

	closed       atomic.Bool
	closeOrderOK atomic.Bool
	closeCalled  chan struct{}
	unlockActive atomic.Int64
	unlockAfter  atomic.Bool

	onceEnter atomic.Bool
	onceClose atomic.Bool
}

func (g *leaseGateStorage) unlock(off int64) error {
	if g.closed.Load() {
		g.unlockAfter.Store(true)
	}
	g.unlockActive.Add(1)
	defer g.unlockActive.Add(-1)

	if off == g.gateOff && g.unlockEnter != nil {
		g.unlockCalls.Add(1)
		if g.onceEnter.CompareAndSwap(false, true) {
			close(g.unlockEnter)
		}
		<-g.unlockAllow
		err := g.storage.unlock(off)
		if g.unlockErr != nil {
			return g.unlockErr
		}
		return err
	}
	return g.storage.unlock(off)
}

func (g *leaseGateStorage) close() error {
	g.closeOrderOK.Store(g.unlockActive.Load() == 0)
	g.closed.Store(true)
	if g.closeCalled != nil && g.onceClose.CompareAndSwap(false, true) {
		close(g.closeCalled)
	}
	return g.storage.close()
}

// distinctLeaseName finds a lease name whose lock byte differs from other.
func distinctLeaseName(other int64) string {
	for i := range 1024 {
		name := "other-" + string(rune('a'+i%26)) + string(rune('0'+i/26))
		if leaseOff(name) != other {
			return name
		}
	}
	panic("no distinct lease byte found")
}

// TestLeaseReleaseUnlocksOutsideBroadcast checks that Release unlocks the byte
// outside db.bcast while keeping db.leases[off] occupied, serializes
// concurrent Release calls onto one unlock, and lets unrelated leases proceed.
func TestLeaseReleaseUnlocksOutsideBroadcast(t *testing.T) {
	// Open a real database and gate unlocks on leaseA.
	db, err := Open(filepath.Join(t.TempDir(), "test.s4db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	nameA := "lease-a"
	offA := leaseOff(nameA)
	nameB := distinctLeaseName(offA)
	wantErr := errors.New("unlock failed")

	gate := &leaseGateStorage{
		storage:     db.s,
		gateOff:     offA,
		unlockEnter: make(chan struct{}),
		unlockAllow: make(chan struct{}),
		unlockErr:   wantErr,
	}
	db.s = gate

	leaseA, ok, err := db.TryLease(nameA)
	if err != nil || !ok {
		t.Fatalf("TryLease(%q): ok=%v err=%v", nameA, ok, err)
	}

	// Start two concurrent Release calls on leaseA.
	relErr1 := make(chan error, 1)
	relErr2 := make(chan error, 1)
	go func() { relErr1 <- leaseA.Release() }()
	select {
	case <-gate.unlockEnter:
	case <-time.After(5 * time.Second):
		t.Fatal("Release did not reach unlock")
	}
	go func() { relErr2 <- leaseA.Release() }()

	// bcast is free while unlock runs.
	locked := db.bcast.Lock()
	_, held := db.leases[offA]
	locked.Unlock()
	if !held {
		t.Fatal("db.leases[offA] was cleared before unlock returned")
	}

	// A waiter and TryLease on offA must not acquire before unlock finishes.
	if got, ok, err := db.TryLease(nameA); err != nil || ok || got != nil {
		t.Fatalf("TryLease while releasing: lease=%v ok=%v err=%v", got, ok, err)
	}
	waitLease := make(chan *Lease, 1)
	waitErr := make(chan error, 1)
	go func() {
		l, err := db.WaitLease(t.Context(), nameA)
		waitLease <- l
		waitErr <- err
	}()
	select {
	case err := <-waitErr:
		t.Fatalf("WaitLease returned early while releasing: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// A second Release must not return before the first unlock finishes.
	select {
	case err := <-relErr2:
		t.Fatalf("second Release returned early while releasing: %v", err)
	case <-time.After(20 * time.Millisecond):
	}

	// A lease on another offset proceeds immediately.
	leaseB, ok, err := db.TryLease(nameB)
	if err != nil || !ok {
		t.Fatalf("TryLease(%q) blocked by %q unlock: ok=%v err=%v", nameB, nameA, ok, err)
	}
	if err := leaseB.Release(); err != nil {
		t.Fatalf("Release(%q): %v", nameB, err)
	}

	// Unblock unlock and confirm both Release calls share the single outcome.
	close(gate.unlockAllow)
	if err := <-relErr1; !errors.Is(err, wantErr) {
		t.Fatalf("first Release err=%v want=%v", err, wantErr)
	}
	if err := <-relErr2; !errors.Is(err, wantErr) {
		t.Fatalf("second Release err=%v want=%v", err, wantErr)
	}
	if got := gate.unlockCalls.Load(); got != 1 {
		t.Fatalf("unlock called %d times, want 1", got)
	}

	// Once unlock finishes, WaitLease acquires and releases cleanly.
	select {
	case err := <-waitErr:
		if err != nil {
			t.Fatalf("WaitLease err=%v", err)
		}
		l := <-waitLease
		if rerr := l.Release(); !errors.Is(rerr, wantErr) {
			t.Fatalf("WaitLease Release err=%v want=%v", rerr, wantErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitLease did not wake after Release finished")
	}
}

// TestLeaseReleaseWaitsBeforeClose checks that Close waits for an in-flight
// unlock outside bcast and that Release after Close skips unlock.
func TestLeaseReleaseWaitsBeforeClose(t *testing.T) {
	// Open a real database and gate unlocks on leaseA.
	db, err := Open(filepath.Join(t.TempDir(), "test.s4db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	nameA := "close-a"
	offA := leaseOff(nameA)
	nameB := distinctLeaseName(offA)

	gate := &leaseGateStorage{
		storage:     db.s,
		gateOff:     offA,
		unlockEnter: make(chan struct{}),
		unlockAllow: make(chan struct{}),
		closeCalled: make(chan struct{}),
	}
	db.s = gate

	leaseA, ok, err := db.TryLease(nameA)
	if err != nil || !ok {
		t.Fatalf("TryLease(%q): ok=%v err=%v", nameA, ok, err)
	}
	leaseB, ok, err := db.TryLease(nameB)
	if err != nil || !ok {
		t.Fatalf("TryLease(%q): ok=%v err=%v", nameB, ok, err)
	}

	// Start Release(leaseA) and wait until unlock is in flight outside bcast.
	relDone := make(chan error, 1)
	go func() { relDone <- leaseA.Release() }()
	select {
	case <-gate.unlockEnter:
	case <-time.After(5 * time.Second):
		t.Fatal("Release did not reach unlock")
	}

	// Close must wait for unlock(offA) before calling storage.close().
	closeDone := make(chan error, 1)
	go func() { closeDone <- db.Close() }()
	select {
	case <-gate.closeCalled:
		t.Fatal("storage.close() ran while lease unlock was in flight")
	case <-time.After(50 * time.Millisecond):
	}

	close(gate.unlockAllow)
	if err := <-relDone; err != nil {
		t.Fatalf("Release(leaseA): %v", err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !gate.closeOrderOK.Load() {
		t.Fatal("storage.close() overlapped with active unlock")
	}

	// Releasing leaseB after Close drops the claim without touching storage.
	if err := leaseB.Release(); err != nil {
		t.Fatalf("Release(leaseB) after Close: %v", err)
	}
	if gate.unlockAfter.Load() {
		t.Fatal("Release called unlock after storage.close()")
	}
}

// TestLeaseReleaseConcurrentStress hammers TryLease, WaitLease, and duplicate
// Release calls across several offsets under the race detector.
func TestLeaseReleaseConcurrentStress(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "stress.s4db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	names := []string{"alpha", "beta", "gamma"}
	holders := make(map[int64]*atomic.Int64, len(names))
	for _, n := range names {
		off := leaseOff(n)
		if _, ok := holders[off]; !ok {
			holders[off] = &atomic.Int64{}
		}
	}

	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 40 {
				name := names[(g+i)%len(names)]
				off := leaseOff(name)
				var l *Lease
				var lerr error
				if (g+i)%2 == 0 {
					var ok bool
					l, ok, lerr = db.TryLease(name)
					if lerr != nil {
						t.Errorf("TryLease(%q): %v", name, lerr)
						return
					}
					if !ok {
						continue
					}
				} else {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					l, lerr = db.WaitLease(ctx, name)
					cancel()
					if lerr != nil {
						t.Errorf("WaitLease(%q): %v", name, lerr)
						return
					}
				}
				if got := holders[off].Add(1); got != 1 {
					t.Errorf("concurrent holders on off %d: %d", off, got)
				}
				holders[off].Add(-1)

				// Call Release concurrently from two goroutines.
				var relWG sync.WaitGroup
				relWG.Add(2)
				go func() {
					defer relWG.Done()
					if rerr := l.Release(); rerr != nil {
						t.Errorf("Release(%q) #1: %v", name, rerr)
					}
				}()
				go func() {
					defer relWG.Done()
					if rerr := l.Release(); rerr != nil {
						t.Errorf("Release(%q) #2: %v", name, rerr)
					}
				}()
				relWG.Wait()
			}
		}()
	}
	wg.Wait()
}
