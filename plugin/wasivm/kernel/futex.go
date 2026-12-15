package kernel

import (
	"context"
	"slices"
	"time"
)

// futexWaiter is one thread waiting on a futex word.
type futexWaiter struct {
	// ch closes when a wake releases the waiter, after woken is set.
	ch    chan struct{}
	woken bool
}

// futexWait blocks the calling thread while the 32-bit word at addr holds
// expected, until a wake on addr releases it. It returns 0 after a wake,
// EAGAIN when the word holds another value, ETIMEDOUT once timeout
// nanoseconds passed, and EINTR when a signal is caught. A negative timeout
// waits forever. The kernel lock makes the check and the wait one step, so no
// wake between them is lost.
func (p *Process) futexWait(ctx context.Context, addr, expected uint32, timeout int64) uint64 {
	// Check the word.
	if addr%4 != 0 {
		return negErrno(EINVAL)
	}
	val, ok := p.inst.Memory().ReadUint32Le(addr)
	switch {
	case !ok:
		return negErrno(EFAULT)
	case val != expected:
		return negErrno(EAGAIN)
	}

	// Join the waiters on the word, in arrival order.
	w := &futexWaiter{ch: make(chan struct{})}
	if p.futexes == nil {
		p.futexes = make(map[uint32][]*futexWaiter)
	}
	p.futexes[addr] = append(p.futexes[addr], w)

	// Wait for a wake, the timeout or a signal.
	var timer <-chan time.Time
	if timeout >= 0 {
		t := time.NewTimer(time.Duration(timeout))
		defer t.Stop()
		timer = t.C
	}
	ictx, release := p.interruptible(ctx)
	defer release()
	reason := waitAny(ictx, timer, []<-chan struct{}{w.ch})
	if w.woken {
		return 0
	}

	// Leave the waiters without a wake.
	p.dropFutexWaiter(addr, w)
	if reason == waitTimer {
		return negErrno(ETIMEDOUT)
	}
	return negErrno(EINTR)
}

// dropFutexWaiter removes w from the waiters on the word at addr.
func (p *Process) dropFutexWaiter(addr uint32, w *futexWaiter) {
	waiters := p.futexes[addr]
	if i := slices.Index(waiters, w); i >= 0 {
		waiters = slices.Delete(waiters, i, i+1)
	}
	p.setFutexWaiters(addr, waiters)
}

// setFutexWaiters records waiters as those on the word at addr.
func (p *Process) setFutexWaiters(addr uint32, waiters []*futexWaiter) {
	if len(waiters) == 0 {
		delete(p.futexes, addr)
		return
	}
	p.futexes[addr] = waiters
}

// futexWake releases up to count threads waiting on the word at addr, the
// longest waiting first, and returns how many it released, or EINVAL for an
// addr no thread can wait on.
func (p *Process) futexWake(addr, count uint32) uint64 {
	// Release the first waiters.
	if addr%4 != 0 {
		return negErrno(EINVAL)
	}
	waiters := p.futexes[addr]
	n := min(int(min(count, 1<<30)), len(waiters))
	for _, w := range waiters[:n] {
		w.woken = true
		close(w.ch)
	}

	// Keep the rest waiting.
	p.setFutexWaiters(addr, slices.Delete(waiters, 0, n))
	return uint64(n)
}
