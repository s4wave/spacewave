//go:build !js

package proxy

import (
	"context"
	"os"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource "github.com/s4wave/spacewave/bldr/resource"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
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
	// empty serviceIDs (stripped by plugin RPC routing) to ResourceService.
	rpcCtrl := bifrost_rpc.NewInvokerController(
		le,
		c.GetBus(),
		controller.NewInfo(ControllerID+"/rpc", Version, controllerDescrip),
		&resourceServiceInvoker{inner: c.client.Invoker()},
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

// resourceServiceInvoker defaults empty serviceIDs to ResourceService before
// forwarding streams to the remote daemon's SRPC client invoker.
type resourceServiceInvoker struct {
	// inner is the underlying proxy Client invoker.
	inner srpc.Invoker
}

// InvokeMethod forwards the stream to inner, filling in ResourceService when serviceID is empty.
func (r *resourceServiceInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	if serviceID == "" {
		serviceID = resource.SRPCResourceServiceServiceID
	}
	return r.inner.InvokeMethod(serviceID, methodID, strm)
}

// _ is a type assertion.
var _ controller.Controller = (*Controller)(nil)
var _ srpc.Invoker = (*resourceServiceInvoker)(nil)
