//go:build !tinygo && !js && !wasip1

package forge_worker_runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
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
		os_devimage_build.NewFactory(),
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

const (
	// envPluginBuildRelease overrides the signed os/release object key used as
	// the sandboxed plugin build toolchain root. Defaults to defaultPluginBuildRelease.
	envPluginBuildRelease = "SPACEWAVE_PLUGIN_BUILD_RELEASE"
	// defaultPluginBuildRelease names the signed Spacewave development OS release
	// carrying go, bun, node, and bldr for sandboxed plugin builds.
	defaultPluginBuildRelease = "os/dev"
)

// pluginBuildReleaseKey returns the os/release object key configured for
// sandboxed plugin builds on this Worker.
func pluginBuildReleaseKey() string {
	if key := strings.TrimSpace(os.Getenv(envPluginBuildRelease)); key != "" {
		return key
	}
	return defaultPluginBuildRelease
}

// newWorkerExecRegistry constructs the Space exec registry for a native Forge
// Worker. When a sandbox registry and mount resolver are attached, immutable
// non-block plugin builds execute inside the sandbox against the signed
// Spacewave toolchain release with read-only copy-on-write devcache mounts and
// the carried TypeScript SDK cursor.
func newWorkerExecRegistry(
	b bus.Bus,
	spaceID string,
	registry *forge_sandbox.Registry,
	consent forge_sandbox.PolicyConsent,
	mounts forge_sandbox.MountResolver,
) *space_exec.Registry {
	// Without a sandbox registry or mount resolver, non-block plugin builds fail
	// closed while block-only repository and Space app builds still run.
	if registry == nil || mounts == nil {
		return space_exec.NewDefaultRegistryWithBus(b)
	}
	return space_exec.NewDefaultRegistryWithSandbox(b, &space_exec.SandboxBuildConfig{
		Registry:      registry,
		Consent:       consent,
		SpaceID:       spaceID,
		MountResolver: mounts,
		Root: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_OsRelease{
				OsRelease: &forge_sandbox.OsReleaseRoot{
					ReleaseObjectKey: pluginBuildReleaseKey(),
				},
			},
		},
	})
}
