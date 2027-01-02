//go:build !js

package proxy

import (
	"context"
	"io"
	"net"
	"os"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	resource "github.com/s4wave/spacewave/resource"
)

// ControllerID is the controllerbus identifier for the resource proxy controller.
const ControllerID = "resource/proxy"

// Version is the component version.
var Version = controller.MustParseVersion("0.0.1")

// controllerDescrip describes the resource proxy controller.
var controllerDescrip = "resource service SRPC proxy to an external Spacewave daemon"

// Controller attaches to an external Spacewave RuntimeTarget and exposes its
// ResourceService on the local controllerbus without opening any local s4db.
type Controller struct {
	*bus.BusController[*Config]
	// client manages the underlying SRPC connection and reconnect lifecycle.
	client *Client
}

// NewFactory constructs the controllerbus factory for resource/proxy.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusControllerFactory(
		b,
		ConfigID,
		ControllerID,
		Version,
		controllerDescrip,
		func() *Config {
			return &Config{}
		},
		func(base *bus.BusController[*Config]) (*Controller, error) {
			return &Controller{
				BusController: base,
				client:        NewClient(base.GetLogger()),
			}, nil
		},
	)
}

// Client returns the underlying proxy Client for target inspection or switching.
func (c *Controller) Client() *Client {
	return c.client
}

// Execute connects to the configured RuntimeTarget, registers the forwarded
// ResourceService on the bus, and waits until ctx is cancelled.
func (c *Controller) Execute(ctx context.Context) error {
	// Resolve the target URI from config, environment override, or default ~/.spacewave socket.
	rawURI := strings.TrimSpace(c.GetConfig().GetTargetUri())
	if rawURI == "" {
		rawURI = strings.TrimSpace(os.Getenv(DaemonSocketEnvVar))
	}
	if rawURI == "" {
		rawURI = DefaultDaemonSocketPath()
		if rawURI == "" {
			return errors.New("resolve default daemon socket path")
		}
	}
	target, err := ParseRuntimeTarget(rawURI)
	if err != nil {
		return err
	}

	// Attach to the RuntimeTarget before publishing ResourceService on the bus.
	if err := c.client.Attach(ctx, target); err != nil {
		return errors.Wrapf(err, "attach to runtime target %s", target.Raw)
	}
	defer c.client.Disconnect()
	le := c.GetLogger()
	le.Infof("resource proxy attached to %s", target.Raw)

	// Register the proxy invoker for ResourceService on the local bus, defaulting
	// empty serviceIDs and re-attaching automatically when the daemon restarts.
	rpcCtrl := bifrost_rpc.NewInvokerController(
		le,
		c.GetBus(),
		controller.NewInfo(ControllerID+"/rpc", Version, controllerDescrip),
		&resourceServiceInvoker{
			ctx:    ctx,
			client: c.client,
			target: target,
		},
		[]string{resource.SRPCResourceServiceServiceID},
	)
	relRPC, err := c.GetBus().AddController(ctx, rpcCtrl, nil)
	if err != nil {
		return errors.Wrap(err, "register proxied ResourceService controller")
	}
	defer relRPC()

	// Stay attached until the controller context ends.
	<-ctx.Done()
	return nil
}

// resourceServiceInvoker defaults empty serviceIDs to ResourceService and
// re-attaches to the daemon automatically when the underlying SRPC transport drops.
type resourceServiceInvoker struct {
	// ctx bounds reconnect attempts to the controller lifetime.
	ctx context.Context
	// client manages the active SRPC connection to target.
	client *Client
	// target is the RuntimeTarget to re-attach to after a daemon restart.
	target RuntimeTarget
	// reconnectMtx serializes reconnect attempts and deduplicates Unix watchers.
	reconnectMtx sync.Mutex
	reconnecting bool
}

// InvokeMethod forwards the stream to the active daemon invoker, filling in
// ResourceService when serviceID is empty and re-attaching on transport EOF.
func (r *resourceServiceInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Fill in ResourceService when plugin RPC routing strips the service prefix.
	if serviceID == "" {
		serviceID = resource.SRPCResourceServiceServiceID
	}

	// Acquire the current live invoker, re-attaching if disconnected.
	inv := r.client.Invoker()
	if inv == nil {
		inv = r.reconnect(nil)
		if inv == nil {
			return false, errors.New("resource proxy not attached to daemon")
		}
	}

	// Forward the stream and trigger reconnect when the daemon connection drops.
	handled, err := inv.InvokeMethod(serviceID, methodID, strm)
	if err != nil && isTransportDrop(err) {
		r.reconnect(inv)
	}
	return handled, err
}

// reconnect serializes re-attaching to r.target when stale is still the active invoker.
func (r *resourceServiceInvoker) reconnect(stale srpc.Invoker) srpc.Invoker {
	// Hold reconnectMtx so concurrent stream EOFs share a single redial.
	r.reconnectMtx.Lock()
	defer r.reconnectMtx.Unlock()
	if cur := r.client.Invoker(); cur != nil && cur != stale {
		return cur
	}
	if err := r.client.Attach(r.ctx, r.target); err == nil {
		return r.client.Invoker()
	}

	// If a Unix daemon is mid-restart, keep at most one fsnotify watcher running.
	if r.target.Scheme == TargetSchemeUnix && !r.reconnecting {
		r.reconnecting = true
		go func() {
			defer func() {
				r.reconnectMtx.Lock()
				r.reconnecting = false
				r.reconnectMtx.Unlock()
			}()
			_ = r.client.WaitReconnectUnix(r.ctx, r.target)
		}()
	}
	return nil
}

// isTransportDrop reports whether err indicates the daemon SRPC connection closed.
func isTransportDrop(err error) bool {
	// Match standard EOF/closed sentinels and starpc stream-closed messages.
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "stream closed") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset")
}

// _ is a type assertion.
var _ controller.Controller = (*Controller)(nil)
var _ srpc.Invoker = (*resourceServiceInvoker)(nil)
