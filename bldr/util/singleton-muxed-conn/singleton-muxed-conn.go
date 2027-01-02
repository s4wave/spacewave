package singleton_muxed_conn

import (
	"context"
	"io"
	"net"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
)

// SingletonMuxedConn treats a net.Listener as a single multiplexed conn.
//
// Only the most recent net.MultiplexedConn will be kept.
// Calls are forwarded to the net.MultiplexConn.
type SingletonMuxedConn struct {
	// ctx is the listener context.
	ctx       context.Context
	ctxCancel context.CancelFunc
	// outbound indicates if the conn is inbound or outbound.
	outbound bool
	// mtx guards the fields below.
	mtx sync.Mutex
	// wakeCh is closed and replaced whenever the active connection changes so
	// every concurrent waiter in WaitConn wakes up.
	wakeCh chan struct{}
	// conn is the most recent conn.
	conn srpc.MuxedConn
	// closedErr indicates the conn is closed if set.
	closedErr error
}

// NewSingletonMuxedConn builds a new singleton MuxedConn.
func NewSingletonMuxedConn(ctx context.Context, outbound bool) *SingletonMuxedConn {
	sctx, sctxCancel := context.WithCancel(ctx)
	return &SingletonMuxedConn{
		ctx:       sctx,
		ctxCancel: sctxCancel,
		outbound:  outbound,
		wakeCh:    make(chan struct{}),
	}
}

// IsClosed returns whether a connection is fully closed.
func (l *SingletonMuxedConn) IsClosed() bool {
	l.mtx.Lock()
	closed := l.closedErr != nil
	l.mtx.Unlock()
	return closed
}

// SetConnection sets the latest MuxedConn and clears old streams.
// returns an error if the Singleton is closed.
func (l *SingletonMuxedConn) SetConnection(conn srpc.MuxedConn) error {
	// Swap the connection under the lock, then close any replaced or rejected
	// connection outside the lock.
	l.mtx.Lock()
	prev := l.conn
	err := l.closedErr
	if err != nil {
		l.conn = nil
	} else {
		l.conn = conn
		l.broadcastLocked()
	}
	l.mtx.Unlock()

	// Close any replaced or rejected connection outside the lock.
	if prev != nil && prev != conn {
		_ = prev.Close()
	}
	if err != nil && conn != nil {
		_ = conn.Close()
	}
	return err
}

// AcceptPump is a goroutine which accepts from a net.Listener.
// Closes the Singleton if Accept() returns an error.
func (l *SingletonMuxedConn) AcceptPump(list net.Listener) {
	for {
		nc, err := list.Accept()
		if err != nil {
			_ = list.Close()
			_ = l.CloseWithErr(err)
			return
		}

		mc, err := srpc.NewMuxedConn(nc, l.outbound, nil)
		if err != nil {
			_ = nc.Close()
			continue
		}

		if err := l.SetConnection(mc); err != nil {
			_ = mc.Close()
			_ = list.Close()
			_ = l.CloseWithErr(err)
			return
		}
	}
}

// OpenStream creates a new stream.
func (l *SingletonMuxedConn) OpenStream(ctx context.Context) (srpc.MuxedStream, error) {
	var out srpc.MuxedStream
	err := l.tryConn(ctx, func(conn srpc.MuxedConn) error {
		var err error
		out, err = conn.OpenStream(ctx)
		return err
	})
	return out, err
}

// AcceptStream accepts a stream opened by the other side.
func (l *SingletonMuxedConn) AcceptStream() (srpc.MuxedStream, error) {
	var out srpc.MuxedStream
	ctx := l.ctx
	err := l.tryConn(ctx, func(conn srpc.MuxedConn) error {
		var err error
		out, err = conn.AcceptStream()
		return err
	})
	return out, err
}

// Close closes the Mplex listener.
func (l *SingletonMuxedConn) Close() error {
	return l.CloseWithErr(nil)
}

// CloseWithErr closes with an error.
// returns the l.closedErr.
func (l *SingletonMuxedConn) CloseWithErr(closeErr error) error {
	// Record the close error and wake waiters under the lock.
	l.mtx.Lock()
	if l.closedErr == nil {
		l.closedErr = closeErr
	}
	if l.closedErr == nil {
		l.closedErr = io.EOF
	}
	err := l.closedErr

	// Cancel the context, detach the active connection, and release the lock.
	l.ctxCancel()
	prev := l.conn
	l.conn = nil
	l.broadcastLocked()
	l.mtx.Unlock()

	// Close the detached connection outside the lock.
	if prev != nil {
		_ = prev.Close()
	}
	return err
}

// broadcastLocked wakes all current WaitConn callers.
// expects mtx to be locked.
func (l *SingletonMuxedConn) broadcastLocked() {
	if l.wakeCh != nil {
		close(l.wakeCh)
		l.wakeCh = make(chan struct{})
	}
}

// WaitConn waits for l.conn or for the Singleton to be closed.
func (l *SingletonMuxedConn) WaitConn(ctx context.Context) (srpc.MuxedConn, error) {
	for {
		var conn srpc.MuxedConn
		var stale srpc.MuxedConn
		var waitCh <-chan struct{}
		l.mtx.Lock()
		err := l.closedErr
		if err == nil {
			if l.conn != nil {
				if l.conn.IsClosed() {
					stale = l.conn
					l.conn = nil
				} else {
					conn = l.conn
				}
			}
			if conn == nil {
				if l.wakeCh == nil {
					l.wakeCh = make(chan struct{})
				}
				waitCh = l.wakeCh
			}
		}
		l.mtx.Unlock()
		if stale != nil {
			_ = stale.Close()
		}
		if err != nil {
			return nil, err
		}
		if conn != nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-l.ctx.Done():
			l.mtx.Lock()
			err := l.closedErr
			l.mtx.Unlock()
			if err == nil || err == context.Canceled {
				err = io.EOF
			}
			return nil, err
		case <-waitCh:
		}
	}
}

// tryConn waits for l.conn, calls the callback, and closes the conn if the
// callback returns an error. tryConn keeps trying until ctx is canceled or the
// Singleton is closed.
func (l *SingletonMuxedConn) tryConn(ctx context.Context, cb func(conn srpc.MuxedConn) error) error {
	for {
		conn, err := l.WaitConn(ctx)
		if err != nil {
			return err
		}

		err = cb(conn)
		if err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return context.Canceled
		default:
		}

		var toClose srpc.MuxedConn
		l.mtx.Lock()
		if l.conn == conn {
			toClose = l.conn
			l.conn = nil
		}
		l.mtx.Unlock()
		if toClose != nil {
			_ = toClose.Close()
		}
	}
}

// _ is a type assertion
var _ srpc.MuxedConn = (*SingletonMuxedConn)(nil)
