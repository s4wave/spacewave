//go:build !js

package spacewave_compose

import (
	"os"
	"strings"
	"sync"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_workspace_authoring_bridge "github.com/s4wave/spacewave/os/workspace/authoring/bridge"
)

// osAuthoringBridgeOnce ensures the Space-scoped OS authoring service registrar
// is registered at most once per process.
var osAuthoringBridgeOnce sync.Once

// registerOSAuthoringBridge registers the Space-scoped, authorized,
// World-pinned, Forge-Bubblewrap-isolated WorkspaceAuthoringService onto every
// mounted SpaceResource mux. It enforces local DevicePolicy consent for each
// Space and never falls back to unsandboxed host make.
func registerOSAuthoringBridge(devicePolicy *device_policy.PolicyStore) {
	osAuthoringBridgeOnce.Do(func() {
		consent := forge_sandbox.NewDevicePolicyGate(
			devicePolicy.Snapshot,
			[]string{forge_sandbox.BackendBwrap},
			true,
		)
		runtime := sandbox_bwrap.NewRuntime("", consent)
		resource_space.RegisterSpaceServiceRegistrar(
			os_workspace_authoring_bridge.NewSpaceServiceRegistrar(
				os_workspace_authoring_bridge.SpaceRegistrarConfig{
					Runtime:      runtime,
					Consent:      consent,
					ToolRoot:     strings.TrimSpace(os.Getenv("SPACEWAVE_KCONFIG_TOOL_ROOT")),
					HelperBinary: strings.TrimSpace(os.Getenv("SPACEWAVE_KCONFIG_HELPER_BIN")),
				},
			),
		)
	})
}
