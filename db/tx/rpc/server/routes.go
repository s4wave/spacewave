// Package tx_rpc_server routes operation streams to the open transactions of an
// RPC server. A client opens a transaction on one stream and runs its operations
// on others, so the server must end those streams before it commits or discards.
package tx_rpc_server

import (
	"strconv"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/tx"
)

// Routes maps the ID of each open transaction to the mux that serves its
// operations. The zero value is ready to use.
type Routes struct {
	// mtx guards the fields below.
	mtx sync.RWMutex
	// next numbers the next transaction.
	next uint64
	// routes holds the open transactions by ID.
	routes map[string]*route
}

// route is one open transaction and the operation streams using it.
type route struct {
	// mux serves the transaction's operations.
	mux srpc.Mux

	// mtx guards the fields below.
	mtx sync.Mutex
	// closing is set once the transaction accepts no more streams.
	closing bool
	// active holds the callback that ends each active stream, by stream ID.
	active map[uint64]func()
	// next is the next stream ID.
	next uint64
	// idle closes when closing is set and active is empty.
	idle chan struct{}
}

// Add serves a transaction's operations with mux and returns its new ID.
func (r *Routes) Add(mux srpc.Mux) string {
	// Number the transaction and publish its route under one lock.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	id := "tx/" + strconv.FormatUint(r.next, 10)
	r.next++
	if r.routes == nil {
		r.routes = make(map[string]*route)
	}
	r.routes[id] = &route{
		mux:    mux,
		active: make(map[uint64]func()),
		idle:   make(chan struct{}),
	}
	return id
}

// Acquire opens an operation stream on the transaction with the given ID.
// Close calls released to end the stream, and the caller calls the returned
// function when the stream has ended. It returns tx.ErrDiscarded when the
// transaction is unknown or closing.
func (r *Routes) Acquire(id string, released func()) (srpc.Invoker, func(), error) {
	// Find the open transaction. A closed one has no route.
	r.mtx.RLock()
	rt := r.routes[id]
	r.mtx.RUnlock()
	if rt == nil {
		return nil, nil, tx.ErrDiscarded
	}

	return rt.acquire(released)
}

// Close removes the transaction with the given ID, ends its operation streams
// and returns once they have all ended. An unknown ID is already closed.
func (r *Routes) Close(id string) {
	// Remove the route first, so only one caller closes the transaction.
	r.mtx.Lock()
	rt := r.routes[id]
	delete(r.routes, id)
	r.mtx.Unlock()

	// Wait outside the registry lock, so other transactions keep working.
	if rt != nil {
		rt.close()
	}
}

// acquire registers an operation stream, or returns tx.ErrDiscarded when the
// transaction is closing.
func (r *route) acquire(released func()) (srpc.Invoker, func(), error) {
	// Refuse a stream that raced with Close, which would outlive the transaction.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if r.closing {
		return nil, nil, tx.ErrDiscarded
	}

	// Register the stream until its caller releases it.
	id := r.next
	r.next++
	r.active[id] = released
	return r.mux, func() { r.release(id) }, nil
}

// release drops an ended stream and wakes close after the last one.
func (r *route) release(id uint64) {
	// A caller may release twice, so only the release that empties active closes idle.
	r.mtx.Lock()
	defer r.mtx.Unlock()
	if _, ok := r.active[id]; !ok {
		return
	}
	delete(r.active, id)
	if r.closing && len(r.active) == 0 {
		close(r.idle)
	}
}

// close ends every operation stream and waits for their releases. Routes.Close
// removes the route first, so it runs once.
func (r *route) close() {
	// Refuse new streams and collect the callbacks that end the active ones.
	r.mtx.Lock()
	r.closing = true
	releases := make([]func(), 0, len(r.active))
	for _, release := range r.active {
		if release != nil {
			releases = append(releases, release)
		}
	}
	if len(r.active) == 0 {
		close(r.idle)
	}
	r.mtx.Unlock()

	// End the streams outside the lock, since a callback may release its stream.
	for _, release := range releases {
		release()
	}
	<-r.idle
}
