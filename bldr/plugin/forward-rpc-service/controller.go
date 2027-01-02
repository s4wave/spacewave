package bldr_plugin_forward_rpc_service

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	backoff "github.com/aperturerobotics/util/backoff/cbackoff"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	bifrost_rpc_access "github.com/s4wave/spacewave/net/rpc/access"
	"github.com/sirupsen/logrus"
)

// ControllerID is the controller ID.
const ControllerID = "bldr/plugin/forward-rpc-service"

// Version is the version of this controller.
var Version = controller.MustParseVersion("0.0.1")

// Controller forwards RPC services to a remote plugin.
type Controller struct {
	*bifrost_rpc_access.ClientController
	// bus is the controller bus.
	bus bus.Bus
	// conf is the config.
	conf *Config
}

// NewController constructs a new controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	conf *Config,
) *Controller {
	// Read the ID filters. Config.Validate checks the service ID regex. Both
	// parse errors are ignored here.
	serviceIdRe, _ := conf.ParseServiceIdRe()
	serverIdRe, _ := conf.ParseServerIdRe()

	// Give each proxied lookup its own backoff when the config sets one.
	var newBackoff func() backoff.BackOff
	if boc := conf.GetBackoff(); !boc.GetEmpty() {
		newBackoff = boc.Construct
	}

	// Build the client controller over the plugin's access service.
	c := &Controller{
		bus:  bus,
		conf: conf,
	}
	c.ClientController = bifrost_rpc_access.NewClientController(
		le,
		controller.NewInfo(
			ControllerID,
			Version,
			"forwards rpc calls to plugin: "+c.conf.GetPluginId(),
		),
		c.PluginLoadAccessClient,
		serviceIdRe,
		serverIdRe,
		false,
		newBackoff,
	)
	return c
}

// PluginLoadAccessClient adds a reference to the plugin and waits for it to be built.
func (c *Controller) PluginLoadAccessClient(
	ctx context.Context,
	released func(),
) (bifrost_rpc_access.SRPCAccessRpcServiceClient, func(), error) {
	sclient, sclientRef, err := bldr_plugin.ExPluginLoadWaitClient(ctx, c.bus, c.conf.GetPluginId(), released)
	if err != nil {
		return nil, nil, err
	}
	return bifrost_rpc_access.NewSRPCAccessRpcServiceClient(sclient), sclientRef.Release, nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
