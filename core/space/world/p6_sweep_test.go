package space_world

import "testing"

func TestOpQueueReleasesBackingArrayWhenEmpty(t *testing.T) {
	// Enqueue 17 admissions so slice growth yields cap > len (32 > 17);
	// draining all 17 must still nil out q.waiting instead of retaining cap=15.
	q := newGroupQueue(t)
	q.add(t, 17)
	q.run(t, 17)

	var waitingCap int
	q.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		waitingCap = cap(q.waiting)
	})
	if waitingCap != 0 {
		t.Fatalf("opQueue retained backing array cap=%d after draining all admissions", waitingCap)
	}
}
