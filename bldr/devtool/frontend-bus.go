//go:build !js

package devtool

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_project_controller "github.com/s4wave/spacewave/bldr/project/controller"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
)

// devtoolFrontendBusController exposes the devtool's FrontendService on the
// host bus under bldr.frontend.Frontend so host plugins reach it through
// plugin-host/bldr.frontend.Frontend.
type devtoolFrontendBusController struct {
	invoker srpc.Invoker
}

// GetControllerInfo returns metadata for devtoolFrontendBusController.
func (c *devtoolFrontendBusController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		"bldr/devtool/frontend-rpc",
		controller.MustParseVersion("0.0.1"),
		"exposes the devtool FrontendService on the host bus",
	)
}

// Execute keeps the controller running until ctx is canceled.
func (c *devtoolFrontendBusController) Execute(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// HandleDirective answers LookupRpcService for bldr.frontend.Frontend.
func (c *devtoolFrontendBusController) HandleDirective(
	_ context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	dir, ok := di.GetDirective().(bifrost_rpc.LookupRpcService)
	if !ok || dir.LookupRpcServiceID() != frontend.SRPCFrontendServiceID {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]bifrost_rpc.LookupRpcServiceValue{c.invoker}), nil)
}

// Close is a no-op for devtoolFrontendBusController.
func (c *devtoolFrontendBusController) Close() error {
	return nil
}

// RegisterFrontendServiceOnBus publishes frontendService on the devtool bus
// under bldr.frontend.Frontend and returns a release function.
func (d *DevtoolBus) RegisterFrontendServiceOnBus(
	ctx context.Context,
	frontendService *bldr_project_controller.FrontendService,
) (func(), error) {
	// Skip registration when frontend development is disabled.
	if frontendService == nil {
		return func() {}, nil
	}

	// Register the SRPC Frontend server on a mux and attach it to the host bus.
	mux := srpc.NewMux()
	if err := frontend.SRPCRegisterFrontend(mux, frontendService); err != nil {
		return nil, err
	}
	return d.AddController(ctx, &devtoolFrontendBusController{invoker: mux})
}
