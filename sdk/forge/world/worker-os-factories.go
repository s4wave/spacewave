//go:build !tinygo && !js && !wasip1

package s4wave_forge_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	os_image_build "github.com/s4wave/spacewave/os/image/build"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
)

// osImageFactories returns the Spacewave OS image build, sign and release
// publish factories. They read and write native s4db volumes, so a worker
// serves them only in a native build.
func osImageFactories(b bus.Bus) []controller.Factory {
	return []controller.Factory{
		os_image_build.NewFactory(),
		os_image_sign.NewFactory(b),
		os_release_publish.NewFactory(),
	}
}

// newHostSandboxRegistry registers native Linux host sandbox adapters with
// local DevicePolicy consent. Browser and WASI builds exclude native OS
// container and boot dependencies.
func newHostSandboxRegistry(
	ctx context.Context,
	consent forge_sandbox.PolicyConsent,
) (*forge_sandbox.Registry, error) {
	return forge_sandbox.NewRegistry(
		ctx,
		sandbox_bwrap.NewRuntime("", consent),
		sandbox_s4fsns.NewRuntime("", consent),
		sandbox_kvmqemu.NewRuntime("", consent, nil),
	)
}
