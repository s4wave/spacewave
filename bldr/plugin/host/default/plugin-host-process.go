//go:build !js && !wasip1

package plugin_host_default

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	plugin_host_controller "github.com/s4wave/spacewave/bldr/plugin/host/controller"
	plugin_host_isojs "github.com/s4wave/spacewave/bldr/plugin/host/isojs"
	plugin_host_process "github.com/s4wave/spacewave/bldr/plugin/host/process"
)

// PluginHostControllerFactories construct the plugin host controller factory.
var PluginHostControllerFactories = [](func(bus bus.Bus) controller.Factory){
	func(b bus.Bus) controller.Factory {
		return plugin_host_process.NewFactory(b)
	},
	func(b bus.Bus) controller.Factory {
		return plugin_host_isojs.NewFactory(b)
	},
}

// PluginHostController is an alias to the plugin host controller type.
type PluginHostController struct {
	// ProcessHost runs native plugins as processes.
	ProcessHost *plugin_host_controller.Controller
	// QuickjsHost runs js plugins under pure-Go IsoJS.
	QuickjsHost *plugin_host_controller.Controller
}

// StartPluginHost starts the plugin host on the controller bus.
//
// webRuntimeID is ignored on the native platform as the web runtime is bundled into the web plugin.
// pluginsStateRoot and pluginsDistRoot are ignored on the web platform as IndexedDB is used.
func StartPluginHost(
	ctx context.Context,
	b bus.Bus,
	pluginsStateRoot,
	pluginsDistRoot string,
	webRuntimeID string,
) (ctrl *PluginHostController, rel func(), err error) {
	// Start the process-based plugin host controller and wait for it to run.
	pluginHostProcessConf := plugin_host_process.NewConfig(pluginsStateRoot, pluginsDistRoot)
	processPluginHostCtrl, _, processPluginHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_controller.Controller](
		ctx,
		b,
		resolver.NewLoadControllerWithConfig(pluginHostProcessConf),
		nil,
	)
	if err != nil {
		return nil, nil, err
	}

	// Start the IsoJS plugin host controller, releasing the process host on
	// failure.
	pluginHostIsojsConf := plugin_host_isojs.NewConfig()
	quickjsHostCtrl, _, quickjsHostRef, err := loader.WaitExecControllerRunningTyped[*plugin_host_controller.Controller](
		ctx,
		b,
		resolver.NewLoadControllerWithConfig(pluginHostIsojsConf),
		nil,
	)
	if err != nil {
		processPluginHostRef.Release()
		return nil, nil, err
	}

	// Return the controller with a release function for both host references.
	ctrl = &PluginHostController{
		ProcessHost: processPluginHostCtrl,
		QuickjsHost: quickjsHostCtrl,
	}
	rel = func() {
		quickjsHostRef.Release()
		processPluginHostRef.Release()
	}
	return ctrl, rel, nil
}
