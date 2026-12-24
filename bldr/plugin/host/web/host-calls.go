package plugin_host_web

import (
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// hostCalls serves the host RPC calls of one web plugin execution and joins
// them when it ends. The web runtime delivers the calls through the bus, so
// the host has no connection whose close would end them.
type hostCalls struct {
	// invoker handles each call until close returns.
	invoker srpc.Invoker

	// mtx guards the fields below.
	mtx sync.Mutex
	// active holds the stream of each running call.
	active map[srpc.Stream]struct{}
	// closed is set once the execution ends. Later calls fail.
	closed bool

	// running counts the calls in active. Add only while mtx is held and
	// closed is false, so close waits for every call that started.
	running sync.WaitGroup
}

// newHostCalls serves calls with invoker.
func newHostCalls(invoker srpc.Invoker) *hostCalls {
	return &hostCalls{invoker: invoker, active: make(map[srpc.Stream]struct{})}
}

// InvokeMethod runs one call. It implements srpc.Invoker.
func (c *hostCalls) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Register the call, unless the execution has ended.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return true, plugin.ErrWorkerGone
	}
	c.active[strm] = struct{}{}
	c.running.Add(1)
	c.mtx.Unlock()

	// Forget it once its handler returned.
	defer func() {
		c.mtx.Lock()
		delete(c.active, strm)
		c.mtx.Unlock()
		c.running.Done()
	}()
	return c.invoker.InvokeMethod(serviceID, methodID, strm)
}

// close refuses later calls, cancels the running ones and returns once every
// handler has returned. The caller may then release what invoker uses. A
// handler that ignores its context holds the caller.
func (c *hostCalls) close() {
	// Take the running calls.
	c.mtx.Lock()
	c.closed = true
	strms := make([]srpc.Stream, 0, len(c.active))
	for strm := range c.active {
		strms = append(strms, strm)
	}
	c.mtx.Unlock()

	// Closing a stream cancels its context, which also ends a blocked read.
	for _, strm := range strms {
		_ = strm.Close()
	}
	c.running.Wait()
}

// _ is a type assertion
var _ srpc.Invoker = ((*hostCalls)(nil))
