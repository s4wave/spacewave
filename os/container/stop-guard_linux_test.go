//go:build linux

package os_container

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// fakeServer is a file server whose progress the test sets.
type fakeServer struct {
	// waiting and ended are the counts Progress returns.
	waiting, ended atomic.Int64
	// disconnects counts the calls of disconnect.
	disconnects atomic.Int64
}

// Progress returns the counts.
func (s *fakeServer) Progress() (waiting, ended int64) { return s.waiting.Load(), s.ended.Load() }

// disconnect ends the waiting requests.
func (s *fakeServer) disconnect() {
	s.disconnects.Add(1)
	s.ended.Add(s.waiting.Swap(0))
}

// TestStopGuard verifies that the guard disconnects a mount only when the
// container should end and requests of that mount wait without any ending.
func TestStopGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Watch a stuck server, a slow one and an idle one.
		var stuck, slow, idle fakeServer
		stuck.waiting.Store(1)
		slow.waiting.Store(1)
		guard := &stopGuard{limit: stopStall}
		defer guard.release()
		stuckMount := guard.add(&stuck, stuck.disconnect)
		slowMount := guard.add(&slow, slow.disconnect)
		idleMount := guard.add(&idle, idle.disconnect)

		// Leave a running container alone.
		time.Sleep(3 * stopStall)
		synctest.Wait()
		if stuck.disconnects.Load() != 0 {
			t.Fatal("the guard disconnected a running container")
		}

		// Disconnect only the stuck server, once.
		guard.arm()
		for range 6 {
			time.Sleep(stopStall / 2)
			slow.ended.Add(1)
			synctest.Wait()
		}
		if stuck.disconnects.Load() != 1 || !errors.Is(guard.disconnected(stuckMount), errDisconnected) {
			t.Fatalf("%d disconnects of the stuck server", stuck.disconnects.Load())
		}
		if slow.disconnects.Load()+idle.disconnects.Load() != 0 || guard.disconnected(slowMount) != nil || guard.disconnected(idleMount) != nil {
			t.Fatal("the guard disconnected a server that answers")
		}

		// Give a request that starts late the whole limit.
		time.Sleep(stopStall / 2)
		idle.waiting.Store(1)
		time.Sleep(stopStall)
		synctest.Wait()
		if idle.disconnects.Load() != 0 {
			t.Fatal("the guard did not wait for a new request")
		}

		// Do nothing after the mounts are gone.
		guard.release()
		guard.arm()
		time.Sleep(3 * stopStall)
		synctest.Wait()
		if idle.disconnects.Load() != 0 {
			t.Fatal("the guard disconnected a mount that is gone")
		}
	})
}
