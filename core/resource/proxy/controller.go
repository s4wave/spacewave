//go:build !js

package proxy

import (
	"context"
	"net"
	"path/filepath"
	"time"

	"github.com/aperturerobotics/fsnotify"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/daemon/localstorage"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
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
	// localPool holds shared read-only s4db handles for same-machine Unix targets.
	localPool *volume_s4db.ReadOnlyPool
	// localVolumes lists verified same-machine .s4wave Volumes advertised by the daemon.
	localVolumes []volume_s4db.VolumeIdentity
	// lastHitVol indexes the Volume that served the most recent local block hit.
	lastHitVol int
	// readPlane tracks whether reads use "none", "srpc", or "s4db_ro".
	readPlane string
	// epoch increments on every lifecycle transition so stale dials never commit.
	epoch uint64
}

// NewClient constructs a disconnected proxy Client.
func NewClient(le *logrus.Entry) *Client {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	return &Client{
		le:        le,
		blocks:    NewBlockCache(DefaultBlockCacheBytes),
		localPool: volume_s4db.NewReadOnlyPool(le, volume_s4db.DefaultReadOnlyCacheBytes),
		readPlane: ReadPlaneNone,
		state:     ProxyState{Phase: PhaseDisconnected},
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
	// Detach any prior connection, claim a new epoch, and release old handles outside bcast.
	var oldPool *volume_s4db.ReadOnlyPool
	var myEpoch uint64
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		// Close any active transport, advance the lifecycle epoch, and mark connecting.
		oldPool = c.closeLocked()
		c.epoch++
		myEpoch = c.epoch
		c.target = target
		c.state = ProxyState{Phase: PhaseConnecting, PendingTarget: target.Raw}
		bcast()
	})
	if oldPool != nil {
		_ = oldPool.Close()
	}

	// Dial the transport and initialize the multiplexed SRPC client.
	conn, err := target.Dial(ctx)
	if err != nil {
		c.setErrorForEpoch(myEpoch, err)
		return err
	}
	rpcClient, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		_ = conn.Close()
		c.setErrorForEpoch(myEpoch, err)
		return errors.Wrap(err, "init srpc client")
	}

	// Discover verified same-machine read-only s4db Volumes only on Unix targets.
	localVols, _ := localstorage.Discover(ctx, rpcClient, target.Scheme == TargetSchemeUnix)
	plane := ReadPlaneSRPC
	var newPool *volume_s4db.ReadOnlyPool
	if len(localVols) > 0 {
		plane = ReadPlaneS4DBRO
		newPool = volume_s4db.NewReadOnlyPool(c.le, volume_s4db.DefaultReadOnlyCacheBytes)
	}

	// Commit only if no concurrent Disconnect/Attach/Reconnect superseded myEpoch.
	return c.commitAttached(myEpoch, target, conn, rpcClient, newPool, localVols, plane)
}

// commitAttached publishes a newly dialed connection if myEpoch is still current;
// otherwise closes conn and newPool cleanly without mutating Client state.
func (c *Client) commitAttached(
	myEpoch uint64,
	target RuntimeTarget,
	conn net.Conn,
	rpcClient srpc.Client,
	newPool *volume_s4db.ReadOnlyPool,
	localVols []volume_s4db.VolumeIdentity,
	plane string,
) error {
	// Check epoch under bcast before installing the transport and local read plane.
	superseded := false
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		// Abort commit if a newer lifecycle transition superseded myEpoch.
		if c.epoch != myEpoch {
			superseded = true
			return
		}
		c.conn = conn
		c.rpcClient = rpcClient
		c.invoker = srpc.NewClientInvoker(rpcClient)

		// Store the verified local read plane, update state, and wake watchers.
		c.localPool = newPool
		c.localVolumes = localVols
		c.lastHitVol = 0
		c.readPlane = plane
		c.state = ProxyState{Phase: PhaseAttached, ActiveTarget: target.Raw}
		bcast()
	})
	if superseded {
		_ = conn.Close()
		if newPool != nil {
			_ = newPool.Close()
		}
		return context.Canceled
	}
	return nil
}

// Disconnect closes the active connection and returns to PhaseDisconnected.
func (c *Client) Disconnect() {
	var oldPool *volume_s4db.ReadOnlyPool
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		oldPool = c.closeLocked()
		c.epoch++
		c.state = ProxyState{Phase: PhaseDisconnected}
		bcast()
	})
	if oldPool != nil {
		_ = oldPool.Close()
	}
}

// reconnectRemote keeps this client in PhaseReconnecting while redialing a
// remote SSH or QUIC target with bounded backoff until attached or cancelled.
func (c *Client) reconnectRemote(ctx context.Context, target RuntimeTarget) error {
	// Transition once to PhaseReconnecting and release the broken transport.
	var oldPool *volume_s4db.ReadOnlyPool
	var myEpoch uint64
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		// Close any active transport, advance epoch, and enter PhaseReconnecting.
		oldPool = c.closeLocked()
		c.epoch++
		myEpoch = c.epoch
		c.target = target
		c.state = ProxyState{Phase: PhaseReconnecting, PendingTarget: target.Raw}
		bcast()
	})
	if oldPool != nil {
		_ = oldPool.Close()
	}

	// Retry dialing directly so Phase never flickers through PhaseConnecting/PhaseError.
	backoff := 50 * time.Millisecond
	const maxBackoff = time.Second
	for {
		if conn, err := target.Dial(ctx); err == nil {
			if rpcClient, rpcErr := srpc.NewClientWithConn(conn, true, nil); rpcErr == nil {
				return c.commitAttached(myEpoch, target, conn, rpcClient, nil, nil, ReadPlaneSRPC)
			}
			_ = conn.Close()
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

// WaitReconnectUnix marks the client reconnecting and watches target.Path's parent
// directory via fsnotify until a restarted daemon re-binds the Unix socket, then
// re-attaches without sleep polling.
func (c *Client) WaitReconnectUnix(ctx context.Context, target RuntimeTarget) error {
	// Require a Unix target and transition cleanly into PhaseReconnecting.
	if target.Scheme != TargetSchemeUnix {
		return errors.New("WaitReconnectUnix requires a unix:// target")
	}
	var oldPool *volume_s4db.ReadOnlyPool
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		// Close any active transport, advance epoch, and mark reconnecting for fsnotify wait.
		oldPool = c.closeLocked()
		c.epoch++
		c.target = target
		c.state = ProxyState{Phase: PhaseReconnecting, PendingTarget: target.Raw}
		bcast()
	})
	if oldPool != nil {
		_ = oldPool.Close()
	}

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

	// Probe immediately once, then wake on fsnotify events until re-attach
	// succeeds. A daemon binds its socket, raising the Create event, before it
	// listens, so a probe between the two is refused and no further event
	// follows; an attach that fails on a live socket is likewise silent. While
	// a socket file exists or the probe fails, retry on a bounded backoff.
	const (
		minRetry = 10 * time.Millisecond
		maxRetry = time.Second
	)
	retry := minRetry
	for {
		status, probeErr := ProbeLiveSocket(ctx, target.Path)
		if probeErr == nil && status == SocketLive {
			if attachErr := c.Attach(ctx, target); attachErr == nil {
				return nil
			}
		}
		var retryC <-chan time.Time
		var timer *time.Timer
		if probeErr != nil || status != SocketAbsent {
			timer = time.NewTimer(retry)
			retryC = timer.C
			retry = min(retry*2, maxRetry)
		} else {
			retry = minRetry
		}
		select {
		case <-ctx.Done():
		case <-watcher.Events:
		case <-retryC:
		case watchErr := <-watcher.Errors:
			if watchErr != nil {
				c.le.WithError(watchErr).Warn("socket directory watch error")
			}
		}
		if timer != nil {
			timer.Stop()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// setErrorForEpoch records a failed connect transition only when myEpoch is still active.
func (c *Client) setErrorForEpoch(myEpoch uint64, err error) {
	var oldPool *volume_s4db.ReadOnlyPool
	c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		if c.epoch != myEpoch {
			return
		}
		oldPool = c.closeLocked()
		c.state = ProxyState{Phase: PhaseError, LastError: err.Error()}
		bcast()
	})
	if oldPool != nil {
		_ = oldPool.Close()
	}
}

// closeLocked closes any open transport connection and detaches any read-only
// pool so callers can close it outside c.bcast; caller must hold c.bcast.
func (c *Client) closeLocked() *volume_s4db.ReadOnlyPool {
	// Close the active network connection when one is open.
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}

	// Clear the SRPC invoker, verified local storage view, and detach the pool.
	oldPool := c.localPool
	c.localPool = nil
	c.rpcClient = nil
	c.invoker = nil
	c.localVolumes = nil
	c.lastHitVol = 0
	c.readPlane = ReadPlaneNone
	return oldPool
}
