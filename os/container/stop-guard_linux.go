//go:build linux

package os_container

import (
	"errors"
	"sync"
	"time"
)

// stopStall is how long a file server may finish nothing while requests wait
// before a container that should end gives up on it.
var stopStall = 60 * time.Second

// errDisconnected reports a mount whose server stopped answering.
var errDisconnected = errors.New("disconnected, since its file server did not answer; its last writes may be lost")

// guardedServer is the file server of one mount as a stopGuard sees it.
type guardedServer interface {
	// Progress returns how many requests wait and how many have ended.
	Progress() (waiting, ended int64)
}

// guardedMount is one mount a stopGuard watches.
type guardedMount struct {
	// server answers the mount's requests.
	server guardedServer
	// disconnect fails the requests that wait, and any later one.
	disconnect func()
	// waited means requests waited at the last look.
	waited bool
	// ended counts the requests that had ended at the last look.
	ended int64
	// lost means the guard disconnected the mount.
	lost bool
}

// stopGuard disconnects a mount that keeps a container from ending. A process
// waits for its writes even when it is killed, since they can belong to other
// processes. When a server never answers, that process keeps the container alive
// and the unmount waiting. After a disconnect the waiting writes fail and both
// end. Mounts whose servers answer, however slowly, or have nothing to do stay
// connected, so the writes of their open files are still stored.
type stopGuard struct {
	// limit is the time between two looks at the servers.
	limit time.Duration
	// mtx guards the fields below.
	mtx sync.Mutex
	// mounts are the watched mounts.
	mounts []*guardedMount
	// timer looks at the servers again. It is nil until the container should end.
	timer *time.Timer
	// released ends the guard's work.
	released bool
}

// add watches a mount. disconnect may run at the same time as an unmount.
func (g *stopGuard) add(server guardedServer, disconnect func()) *guardedMount {
	// Remember it for each look.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	m := &guardedMount{server: server, disconnect: disconnect}
	g.mounts = append(g.mounts, m)
	return m
}

// arm starts looking at the servers, since the container should end now.
func (g *stopGuard) arm() {
	// Start once.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if g.timer != nil || g.released {
		return
	}
	for _, m := range g.mounts {
		m.look()
	}
	g.timer = time.AfterFunc(g.limit, g.check)
}

// release ends the guard's work once the mounts are gone.
func (g *stopGuard) release() {
	// Keep a look that already started from doing anything.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	g.released = true
	if g.timer != nil {
		g.timer.Stop()
	}
}

// check disconnects every mount that finished nothing since the last look while
// requests waited.
func (g *stopGuard) check() {
	// Leave mounts alone that are gone.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if g.released {
		return
	}

	// Look at each server, and again later.
	for _, m := range g.mounts {
		if stuck := m.look(); stuck && !m.lost {
			m.lost = true
			m.disconnect()
		}
	}
	g.timer.Reset(g.limit)
}

// disconnected returns errDisconnected when the guard disconnected m.
func (g *stopGuard) disconnected(m *guardedMount) error {
	// Read what check decided.
	g.mtx.Lock()
	defer g.mtx.Unlock()
	if m.lost {
		return errDisconnected
	}
	return nil
}

// look records the server's progress and reports whether it made none since the
// last look while requests waited the whole time.
func (m *guardedMount) look() bool {
	waiting, ended := m.server.Progress()
	stuck := m.waited && waiting != 0 && ended == m.ended
	m.waited, m.ended = waiting != 0, ended
	return stuck
}
