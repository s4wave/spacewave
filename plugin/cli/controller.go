package cli_plugin

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	s4wave_cli_terminal "github.com/s4wave/spacewave/sdk/cli/terminal"
)

// ControllerID is the controller identifier.
const ControllerID = "plugin/cli"

// Version is the component version.
var Version = controller.MustParseVersion("0.0.1")

// Controller serves the browser CLI terminal RPC surface.
type Controller struct {
	*bus.BusController[*Config]

	// mux serves the plugin's resource service.
	mux srpc.Invoker
}

// NewFactory constructs the component factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusControllerFactory(
		b,
		ConfigID,
		ControllerID,
		Version,
		"spacewave cli browser terminal controller",
		func() *Config {
			return &Config{}
		},
		func(base *bus.BusController[*Config]) (*Controller, error) {
			// Serve the terminal on the plugin's resource root, so the caller can
			// attach the Session it lends.
			rootMux := resource_server.NewResourceMux(func(mux srpc.Mux) error {
				return s4wave_cli_terminal.SRPCRegisterCliTerminalService(mux, NewTerminalService(OpenLentSession))
			})
			mux := srpc.NewMux()
			if err := resource_server.NewResourceServer(rootMux, ControllerID).Register(mux); err != nil {
				return nil, err
			}
			return &Controller{BusController: base, mux: NewHostSetInvoker(mux)}, nil
		},
	)
}

// NewHostSetInvoker serves inv to the pages and to the plugins the host starts
// itself, and refuses every other plugin with ErrNotHostPlugin. Pages lend their
// Sessions to this plugin, so no other plugin has a reason to call it. The
// Resource server separately limits each plugin to the resources it opened.
func NewHostSetInvoker(inv srpc.Invoker) srpc.Invoker {
	return srpc.InvokerFunc(func(serviceID, methodID string, strm srpc.Stream) (bool, error) {
		if caller := bldr_plugin.PluginCallerFromContext(strm.Context()); caller != nil && !caller.GetHostSet() {
			return true, bldr_plugin.ErrNotHostPlugin
		}
		return inv.InvokeMethod(serviceID, methodID, strm)
	})
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Inspect the requested RPC service directive.
	switch d := di.GetDirective().(type) {
	case bifrost_rpc.LookupRpcService:
		// Resolve the plugin's resource service when its ID matches.
		if d.LookupRpcServiceID() == resource.SRPCResourceServiceServiceID {
			return directive.R(bifrost_rpc.NewLookupRpcServiceResolver(c.mux), nil)
		}
	}

	// Leave unsupported RPC services unresolved.
	return nil, nil
}

// _ is a type assertion.
var _ controller.Controller = (*Controller)(nil)
