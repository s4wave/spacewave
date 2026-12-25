//go:build linux

package os_container

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestStopGuard verifies that the guard disconnects the mounts only when a
// container that should end finishes no request for the limit.
func TestStopGuard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Leave a running container alone, however idle it is.
		var disconnects atomic.Int32
		guard := &stopGuard{limit: stopStall}
		guard.add(func() { disconnects.Add(1) })
		guard.progress()
		time.Sleep(2 * stopStall)
		synctest.Wait()
		if disconnects.Load() != 0 {
			t.Fatal("the guard disconnected a running container")
		}

		// Leave a stop alone while its requests finish.
		guard.arm()
		for range 5 {
			time.Sleep(stopStall - time.Second)
			guard.progress()
		}
		synctest.Wait()
		if disconnects.Load() != 0 {
			t.Fatal("the guard disconnected a stop that made progress")
		}

		// Disconnect once none finishes.
		time.Sleep(stopStall + time.Second)
		synctest.Wait()
		if disconnects.Load() != 1 {
			t.Fatalf("%d disconnects of a stuck stop", disconnects.Load())
		}

		// Do nothing after the mounts are gone.
		guard.release()
		guard.progress()
		guard.arm()
		time.Sleep(2 * stopStall)
		synctest.Wait()
		if disconnects.Load() != 1 {
			t.Fatal("the guard disconnected mounts that are gone")
		}
	})
}
