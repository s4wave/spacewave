//go:build linux

package os_container

import (
	"sync"
	"sync/atomic"
	"time"
)

// stopStall is how long a container that should end may go without a finished
// request on any of its s4fs mounts.
const stopStall = 30 * time.Second

// stopGuard disconnects the s4fs mounts of a container that should end but
// cannot. A process waits for its writes even when it is killed, since they can
// belong to other processes. When a server never answers, that process keeps the
// container alive and the unmount waiting. After the guard disconnects the mounts,
// the waiting writes fail and both end.
type stopGuard struct {
	// limit is how long the mounts may finish no request.
	limit time.Duration
	// timer runs once the container should end, and starts over with each finished
	// request. It is nil before that.
	timer atomic.Pointer[time.Timer]
	// mtx guards the fields below.
	mtx sync.Mutex
	// disconnect holds the function that disconnects each mount.
	disconnect []func()
	// released ends the guard's work.
	released bool
}

// add has the guard disconnect a mount with fn, which may run more than once.
func (g *stopGuard) add(fn func()) {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	g.disconnect = append(g.disconnect, fn)
}

// progress reports that a mount finished a request. It takes no lock.
func (g *stopGuard) progress() {
	if timer := g.timer.Load(); timer != nil {
		timer.Reset(g.limit)
	}
}

// arm starts the limit, since the container should end now.
func (g *stopGuard) arm() {
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if g.timer.Load() == nil && !g.released {
		g.timer.Store(time.AfterFunc(g.limit, g.fire))
	}
}

// release ends the guard's work once the mounts are gone.
func (g *stopGuard) release() {
	// Keep a request that finishes late from starting the limit again.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	g.released = true
	if timer := g.timer.Swap(nil); timer != nil {
		timer.Stop()
	}
}

// fire disconnects every mount.
func (g *stopGuard) fire() {
	// Leave mounts alone that are gone.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if g.released {
		return
	}
	println("container: no s4fs request finished for " + g.limit.String() + " during a stop; disconnecting the mounts")
	for _, fn := range g.disconnect {
		fn()
	}
}
