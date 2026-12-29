//go:build !tinygo && (js || wasip1)

package forge_worker_runtime

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/db/world"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// osImageFactories returns no factories: the Spacewave OS image controllers
// need native s4db volumes, which this platform lacks.
func osImageFactories(bus.Bus) []controller.Factory {
	return nil
}

// hostSandboxCacheRoot returns no directory: these targets run no sandbox.
func hostSandboxCacheRoot() string { return "" }

// newHostSandboxRegistry returns an empty sandbox registry on browser and WASI
// targets where native Linux bwrap and s4fs-ns adapters are unavailable.
func newHostSandboxRegistry(
	ctx context.Context,
	_ world.Engine,
	_ forge_sandbox.PolicyConsent,
	_ *forge_hostaccess.Policy,
) (*forge_sandbox.Registry, error) {
	return forge_sandbox.NewRegistry(ctx)
}

// newWorkerExecRegistry returns the default space exec registry on browser and
// WASI targets where native sandboxed plugin builds are unavailable.
func newWorkerExecRegistry(
	b bus.Bus,
	_ string,
	_ *forge_sandbox.Registry,
	_ forge_sandbox.PolicyConsent,
	_ forge_sandbox.MountResolver,
) *space_exec.Registry {
	return space_exec.NewDefaultRegistryWithBus(b)
}
