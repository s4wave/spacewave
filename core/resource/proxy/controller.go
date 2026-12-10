//go:build !js

package proxy

import (
	"context"
	"net"
	"path/filepath"

	"github.com/aperturerobotics/fsnotify"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// Client manages one persistent multiplexed SRPC connection to a RuntimeTarget,
// supporting clean target switching and fsnotify-driven reconnect on Unix sockets.
type Client struct {
	// le logs connection and reconnect transitions.
	le *logrus.Entry
	// blocks caches immutable plugin asset blocks fetched from the daemon.
	blocks *BlockCache
	// bcast guards state, conn, rpcClient, and invoker and wakes state watchers.
	bcast broadcast.Broadcast
	// state holds the current ProxyState.
	state ProxyState
	// target is the active or pending RuntimeTarget.
	target RuntimeTarget
	// conn is the active underlying transport connection.
	conn net.Conn
	// rpcClient is the multiplexed SRPC client over conn.
	rpcClient srpc.Client
	// invoker adapts rpcClient to srpc.Invoker for LookupRpcService forwarding.
	invoker srpc.Invoker
}

// NewClient constructs a disconnected proxy Client.
func NewClient(le *logrus.Entry) *Client {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	return &Client{
		le:     le,
		blocks: NewBlockCache(DefaultBlockCacheBytes),
		state:  ProxyState{Phase: PhaseDisconnected},
	}
}

// State returns the current ProxyState snapshot.
func (c *Client) State() ProxyState {
	var st ProxyState
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		st = c.state
	})
	return st
}

// Blocks returns the client-side immutable plugin asset BlockCache.
func (c *Client) Blocks() *BlockCache { return c.blocks }

// Invoker returns the active SRPC Invoker when attached, or nil otherwise.
func (c *Client) Invoker() srpc.Invoker {
	var inv srpc.Invoker
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		inv = c.invoker
	})
	return inv
}

// RPC returns the active SRPC Client when attached, or nil otherwise.
func (c *Client) RPC() srpc.Client {
	var rpc srpc.Client
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rpc = c.rpcClient
	})
	return rpc
}

// Attach detaches any existing target and dials target, publishing connecting -> attached
// (or error) transitions matching RuntimeTargetSwitcher.tla.
func (c *Client) Attach(ctx context.Context, target RuntimeTarget) error {
	// Detach any prior connection before dialing the new target.
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		c.closeLocked()
		c.target = target
		c.state = ProxyState{Phase: PhaseConnecting, PendingTarget: target.Raw}
		bcast()
	})

	// Dial the transport and initialize the multiplexed SRPC client.
	conn, err := target.Dial(ctx)
	if err != nil {
		c.setError(err)
		return err
	}
	rpcClient, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		_ = conn.Close()
		c.setError(err)
		return errors.Wrap(err, "init srpc client")
	}

	// Publish the attached state and active invoker.
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		// Store the active transport, SRPC client, and attached snapshot, then wake watchers.
		c.conn = conn
		c.rpcClient = rpcClient
		c.invoker = srpc.NewClientInvoker(rpcClient)
		c.state = ProxyState{Phase: PhaseAttached, ActiveTarget: target.Raw}
		bcast()
	})
	return nil
}

// Disconnect closes the active connection and returns to PhaseDisconnected.
func (c *Client) Disconnect() {
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		c.closeLocked()
		c.state = ProxyState{Phase: PhaseDisconnected}
		bcast()
	})
}

// WaitReconnectUnix marks the client reconnecting and watches target.Path's parent
// directory via fsnotify until a restarted daemon re-binds the Unix socket, then
// re-attaches without sleep polling.
func (c *Client) WaitReconnectUnix(ctx context.Context, target RuntimeTarget) error {
	// Require a Unix target and transition cleanly into PhaseReconnecting.
	if target.Scheme != TargetSchemeUnix {
		return errors.New("WaitReconnectUnix requires a unix:// target")
	}
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		c.closeLocked()
		c.target = target
		c.state = ProxyState{Phase: PhaseReconnecting, PendingTarget: target.Raw}
		bcast()
	})

	// Watch the socket directory before probing so no bind event is missed.
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return errors.Wrap(err, "create fsnotify watcher")
	}
	defer func() { _ = watcher.Close() }()
	dir := filepath.Dir(target.Path)
	if err := watcher.Add(dir); err != nil {
		return errors.Wrapf(err, "watch socket dir %q", dir)
	}

	// Probe immediately once, then wake on fsnotify events until re-attach succeeds.
	for {
		status, probeErr := ProbeLiveSocket(ctx, target.Path)
		if probeErr == nil && status == SocketLive {
			if attachErr := c.Attach(ctx, target); attachErr == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-watcher.Events:
		case watchErr := <-watcher.Errors:
			if watchErr != nil {
				c.le.WithError(watchErr).Warn("socket directory watch error")
			}
		}
	}
}

// setError records a failed connect transition under c.bcast.
func (c *Client) setError(err error) {
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		c.closeLocked()
		c.state = ProxyState{Phase: PhaseError, LastError: err.Error()}
		bcast()
	})
}

// closeLocked closes any open transport connection; caller must hold c.mtx.
func (c *Client) closeLocked() {
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.rpcClient = nil
	c.invoker = nil
}
