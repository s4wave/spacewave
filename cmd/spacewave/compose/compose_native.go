//go:build !js

package spacewave_compose

import (
	"sync"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/bldr/entrypoint/compose"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	spacewave_cli "github.com/s4wave/spacewave/cmd/spacewave/cli"
	"github.com/s4wave/spacewave/core/checkoutroot"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	oshost_controller "github.com/s4wave/spacewave/core/oshost/controller"
	core_paper "github.com/s4wave/spacewave/core/paper"
	core_poserecorder "github.com/s4wave/spacewave/core/poserecorder"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	launcher "github.com/s4wave/spacewave/core/provider/spacewave/launcher/controller"
	"github.com/s4wave/spacewave/core/resource/desktop/statusprojector"
	resource_listener "github.com/s4wave/spacewave/core/resource/listener"
	resource_root_controller "github.com/s4wave/spacewave/core/resource/root/controller"
	track_spacekeys "github.com/s4wave/spacewave/core/space/trackkeys"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	space_world_replica_controller "github.com/s4wave/spacewave/core/space/world/replica/controller"
	core_tagdetector "github.com/s4wave/spacewave/core/tagdetector"
	terminal_remoteshell "github.com/s4wave/spacewave/core/terminal/remoteshell"
	terminal_sshdelegate "github.com/s4wave/spacewave/core/terminal/sshdelegate"
	core_timelinerunner "github.com/s4wave/spacewave/core/timelinerunner"
	"github.com/s4wave/spacewave/core/transport"
	forge_skiffos "github.com/s4wave/spacewave/forge/lib/skiffos"
	forge_skiffos_audit "github.com/s4wave/spacewave/forge/lib/skiffos/audit"
	forge_skiffos_update "github.com/s4wave/spacewave/forge/lib/skiffos/update"
	"github.com/s4wave/spacewave/media/camera"
	"github.com/s4wave/spacewave/media/display"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	track_relay "github.com/s4wave/spacewave/media/track/relay"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	os_image_build "github.com/s4wave/spacewave/os/image/build"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
	os_system_controller "github.com/s4wave/spacewave/os/system/controller"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
)

// composeNative adds the native host controllers and CLI commands.
//
// The process owns one listener status broker, shared by serve's socket
// listener, the root resource controller, and the status projector. The
// process also owns one collector frees switch, one
// format upgrade decision and one block cache budget. serve's flags set all
// three, and the host storage reads them as each Volume opens. The process owns one Device
// policy store. serve loads the store before starting the bus, and the root
// resource consults the store for the plugins granted Space Secrets. The app
// upgrades formats on its own, since a person cannot pass the app a flag. The
// development CLI asks the operator to opt in.
func composeNative(composition *compose.Composition) {
	// Create the shared brokers.
	status := resource_listener.NewStatusBroker()
	frees := spacewave_cli.NewCollectorFrees()
	upgrade := spacewave_cli.NewFormatUpgrade(func() bool { return composition.Distribution })
	cache := spacewave_cli.NewVolumeCache()

	// Apply the same device policy to authoring and build execution.
	devicePolicy := &device_policy.PolicyStore{}
	registerOSAuthoringBridge(devicePolicy)
	RegisterOSSourcesService(devicePolicy)
	RegisterOSBuildService(devicePolicy)

	// Configure the native desktop action and volume callbacks.
	composition.NativeAction = openDesktop
	composition.ConfigureVolume = func(id string, conf config.Config) {
		frees.ConfigureVolume(id, conf)
		upgrade.ConfigureVolume(id, conf)
		cache.ConfigureVolume(id, conf)
	}

	// Install the Device capability and replica factories on every Session bus.
	var checkoutPublications sync.Mutex
	virtualDisplaySessions := display_virtual.NewSessionRegistry()
	sandbox_reconciler.SetVirtualDisplayRegistry(virtualDisplaySessions)
	transportOptions := []transport.SessionTransportOption{transport.WithChildFactories(
		func(b bus.Bus) controller.Factory {
			return camera.NewFactory(b, camera.WithKeyMounter(track_spacekeys.MountSpace))
		},
		func(b bus.Bus) controller.Factory { return track_relay.NewFactory(b) },
		func(b bus.Bus) controller.Factory {
			return checkoutroot.NewFactory(b, bldr_plugin.PluginVolumeID, &checkoutPublications)
		},
		func(b bus.Bus) controller.Factory {
			return display.NewFactoryWithVirtualSessions(b, virtualDisplaySessions)
		},
		func(b bus.Bus) controller.Factory { return terminal_remoteshell.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return core_paper.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return terminal_sshdelegate.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return space_world_replica_controller.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return core_tagdetector.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return core_poserecorder.NewFactory(b) },
		func(b bus.Bus) controller.Factory { return core_timelinerunner.NewFactory(b) },
		func(_ bus.Bus) controller.Factory { return forge_skiffos.NewFactory() },
		func(_ bus.Bus) controller.Factory { return forge_skiffos_audit.NewFactory() },
		func(_ bus.Bus) controller.Factory { return forge_skiffos_update.NewFactory() },
		func(_ bus.Bus) controller.Factory { return os_devimage_build.NewFactory() },
		func(_ bus.Bus) controller.Factory { return os_image_build.NewFactory() },
		func(_ bus.Bus) controller.Factory { return os_image_name.NewFactory() },
		func(b bus.Bus) controller.Factory { return os_image_sign.NewFactory(b) },
		func(_ bus.Bus) controller.Factory { return os_release_publish.NewFactory() },
	)}
	composition.Factories = append(composition.Factories, func(b bus.Bus) []controller.Factory {
		// Register os/system and os-host on each Session bus with root bus access.
		sessionOpts := append(append([]transport.SessionTransportOption(nil), transportOptions...),
			transport.WithChildFactories(
				func(_ bus.Bus) controller.Factory { return os_system_controller.NewFactory(b) },
				func(sb bus.Bus) controller.Factory { return oshost_controller.NewFactory(sb, b, devicePolicy) },
			),
		)
		return []controller.Factory{
			provider_local.NewFactory(b, sessionOpts...),
			provider_spacewave.NewFactory(b, sessionOpts...),
			forge_skiffos.NewFactory(),
			forge_skiffos_audit.NewFactory(),
			forge_skiffos_update.NewFactory(),
			os_devimage_build.NewFactory(),
			os_image_build.NewFactory(),
			os_image_name.NewFactory(),
			os_image_sign.NewFactory(b),
			os_release_publish.NewFactory(),
		}
	})

	// Share the listener status broker with the root resource and status projector.
	composition.Factories = append(composition.Factories, func(b bus.Bus) []controller.Factory {
		return []controller.Factory{
			resource_root_controller.NewFactory(
				b,
				resource_root_controller.WithListenerStatusBroker(status),
				resource_root_controller.WithPluginSecretGrant(devicePolicy),
			),
			statusprojector.NewFactory(b, statusprojector.WithListenerStatusBroker(status)),

			// Installed hosts retain the application operation factory for
			// local worlds.
			space_world_optypes.NewFactory(b),

			// Replacement and relaunch target this process's executable and
			// lifetime.
			launcher.NewFactory(b),
		}
	})

	// Register the native CLI commands sharing the process listener status broker.
	composition.Commands = append(composition.Commands, func(getBus func() cli_entrypoint.CliBus) []*cli.Command {
		return spacewave_cli.NewCliCommands(getBus, status, frees, upgrade, cache, devicePolicy)
	})
	composition.Flags = append(composition.Flags, spacewave_cli.NewRootFlags()...)
}
