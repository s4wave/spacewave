//go:build !goscript

package plugin_host_isojs

import (
	"container/heap"
	"time"

	"github.com/aperturerobotics/isojs/vm"
)

// pluginTimer is one pending setTimeout or setInterval call.
type pluginTimer struct {
	// id names the timer to the plugin.
	id int64
	// fn is the function to call.
	fn vm.Value
	// due is when to call fn next.
	due time.Time
	// interval is the time between two calls, or zero to call fn once.
	interval time.Duration
	// index is the timer's place in the heap.
	index int
}

// timerQueue holds a plugin's pending timers. Only the goroutine that runs the
// plugin's event loop uses it, so a timer needs no goroutine of its own and
// none is left when the loop returns. Adding, removing and firing a timer cost
// O(log n) in the number of pending timers.
type timerQueue struct {
	// lastID is the id of the newest timer.
	lastID int64
	// pending finds the timers by id.
	pending map[int64]*pluginTimer
	// order holds the same timers, the one due first at its root.
	order timerHeap
}

// add queues timer and returns the id it assigns to it.
func (q *timerQueue) add(timer *pluginTimer) int64 {
	// Give the timer the next id and queue it under it.
	if q.pending == nil {
		q.pending = make(map[int64]*pluginTimer)
	}
	q.lastID++
	timer.id = q.lastID
	q.pending[timer.id] = timer
	heap.Push(&q.order, timer)
	return timer.id
}

// remove drops the timer called id, if it is still pending.
func (q *timerQueue) remove(id int64) {
	timer, ok := q.pending[id]
	if !ok {
		return
	}
	delete(q.pending, id)
	heap.Remove(&q.order, timer.index)
}

// first returns the timer that is due first, or nil when none is pending.
func (q *timerQueue) first() *pluginTimer {
	if len(q.order) == 0 {
		return nil
	}
	return q.order[0]
}

// fire takes the timer that is due first and returns its function. An interval
// is due again one interval after now. The queue must not be empty.
func (q *timerQueue) fire(now time.Time) vm.Value {
	// Drop a single timer, or move an interval to its next turn.
	timer := q.order[0]
	if timer.interval == 0 {
		q.remove(timer.id)
		return timer.fn
	}
	timer.due = now.Add(timer.interval)
	heap.Fix(&q.order, 0)
	return timer.fn
}

// timerHeap orders timers by due time, then by age. It implements
// heap.Interface.
type timerHeap []*pluginTimer

// Len returns the number of timers.
func (h timerHeap) Len() int { return len(h) }

// Less reports whether timer i runs before timer j.
func (h timerHeap) Less(i, j int) bool {
	if h[i].due.Equal(h[j].due) {
		return h[i].id < h[j].id
	}
	return h[i].due.Before(h[j].due)
}

// Swap exchanges timers i and j.
func (h timerHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

// Push appends a timer.
func (h *timerHeap) Push(x any) {
	timer := x.(*pluginTimer)
	timer.index = len(*h)
	*h = append(*h, timer)
}

// Pop removes the last timer.
func (h *timerHeap) Pop() any {
	// Clear the slot, so the array does not keep the timer.
	last := len(*h) - 1
	timer := (*h)[last]
	(*h)[last] = nil
	*h = (*h)[:last]
	return timer
}

// _ is a type assertion.
var _ heap.Interface = (*timerHeap)(nil)
