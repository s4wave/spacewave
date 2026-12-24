//go:build !goscript

package plugin_host_isojs

import (
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/isojs/vm"
)

// TestTimerQueue fires timers in due order, repeats an interval, runs equal
// times in the order they were set, and forgets a removed timer.
func TestTimerQueue(t *testing.T) {
	// Queue timers out of order, with their due time in fn.
	var q timerQueue
	start := time.Unix(1000, 0)
	add := func(ms int, interval time.Duration) int64 {
		return q.add(&pluginTimer{
			fn:       vm.NumValue(float64(ms)),
			due:      start.Add(time.Duration(ms) * time.Millisecond),
			interval: interval,
		})
	}
	add(30, 0)
	dropped := add(5, 0)
	add(10, 15*time.Millisecond)
	add(30, 0)
	add(20, 0)
	q.remove(dropped)
	q.remove(dropped)

	// The interval of 15 ms runs at 10, 25 and 40 ms.
	var fired []float64
	for range 6 {
		next := q.first()
		fired = append(fired, q.fire(next.due).Num)
	}
	if want := []float64{10, 20, 10, 30, 30, 10}; !slices.Equal(fired, want) {
		t.Fatalf("fired %v, want %v", fired, want)
	}
	if len(q.pending) != 1 || len(q.order) != 1 {
		t.Fatalf("%d and %d timers are pending, want the interval only", len(q.pending), len(q.order))
	}
}
