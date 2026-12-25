//go:build !tinygo && !js && !wasip1

package s4wave_forge_world

import (
	"context"
	"os"
	"path/filepath"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/world"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	sandbox_checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	sandbox_kvmqemu "github.com/s4wave/spacewave/forge/sandbox/kvmqemu"
	sandbox_mountpolicy "github.com/s4wave/spacewave/forge/sandbox/mountpolicy"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	os_image_build "github.com/s4wave/spacewave/os/image/build"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
)

// osImageFactories returns the Spacewave OS image build, name, sign and release
// publish factories. They read and write native s4db volumes, so a worker
// serves them only in a native build.
func osImageFactories(b bus.Bus) []controller.Factory {
	return []controller.Factory{
		os_devimage_build.NewFactory(nil),
		os_image_build.NewFactory(),
		os_image_name.NewFactory(),
		os_image_sign.NewFactory(b),
		os_release_publish.NewFactory(),
	}
}

// hostSandboxCacheRoot returns the directory that holds this Worker's sandbox
// cache mounts: in the plugin's state directory, else in the user's cache
// directory. It returns an empty string when the host has neither.
func hostSandboxCacheRoot() string {
	// Prefer the state the plugin host keeps for this process.
	base := bldr_plugin.StateDir()
	if base == "" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(dir, "spacewave")
	}
	return filepath.Join(base, "sandbox-cache")
}

// envSandboxHostPaths names the environment variable in which the operator of this
// Device lists the host paths a sandbox may bind, separated like PATH. Every
// other host path in a SandboxSpec is refused, because any writer of the Space
// can write a spec.
const envSandboxHostPaths = "SPACEWAVE_SANDBOX_HOST_PATHS"

// newHostSandboxRegistry registers native Linux host sandbox adapters with
// local DevicePolicy consent and World checkpoint storage. A KVM guest's
// display uses the render node only when host grants it. Browser and WASI
// builds exclude native OS container and boot dependencies.
func newHostSandboxRegistry(
	ctx context.Context,
	engine world.Engine,
	consent forge_sandbox.PolicyConsent,
	host *forge_hostaccess.Policy,
) (*forge_sandbox.Registry, error) {
	// Attach WorldEngine checkpoint storage when available on this host.
	var cpStore *sandbox_checkpoint.Store
	if engine != nil {
		cpStore = &sandbox_checkpoint.Store{
			WorldEngine: engine,
		}
	}

	// Read the operator's allowlist of host paths. It is empty by default.
	hostPaths, err := sandbox_mountpolicy.NewHostPaths(filepath.SplitList(os.Getenv(envSandboxHostPaths))...)
	if err != nil {
		return nil, errors.Wrap(err, envSandboxHostPaths)
	}

	// Give KVM guests the render node the operator lists.
	var renderNode string
	if host.CheckDevice(sandbox_kvmqemu.DefaultRenderNode) == nil {
		renderNode = sandbox_kvmqemu.DefaultRenderNode
	}
	return forge_sandbox.NewRegistry(
		ctx,
		sandbox_bwrap.NewRuntime("", consent),
		sandbox_s4fsns.NewRuntimeWithConfig(sandbox_s4fsns.Config{
			Consent:         consent,
			HostPaths:       hostPaths,
			CheckpointStore: cpStore,
		}),
		sandbox_kvmqemu.NewRuntimeWithConfig(sandbox_kvmqemu.Config{
			Consent:         consent,
			HostPaths:       hostPaths,
			CheckpointStore: cpStore,
			RenderNode:      renderNode,
		}),
	)
}
