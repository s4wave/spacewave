//go:build !tinygo && (js || wasip1)

package s4wave_forge_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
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
