package forge_lib_sandbox

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// Factory constructs unified sandbox ExecController instances bound to one
// Worker's admission ledger and backend registry.
type Factory struct {
	// bus is the controller bus.
	bus bus.Bus
	// admission belongs to the Worker that registered this factory.
	admission Admission
	// registry holds the host's SandboxRuntime adapters.
	registry *forge_sandbox.Registry
	// consent checks local DevicePolicy before executing a sandbox.
	consent forge_sandbox.PolicyConsent
	// mounts opens what a spec reads from the Space and the Worker's caches, or
	// is nil on a Worker that supports neither.
	mounts forge_sandbox.MountResolver
}

// NewWorkerFactory binds unified sandbox execution to one Worker's admission
// and host backend registry.
//
// The name differs from NewFactory on purpose so Bldr does not bundle this
// factory at bus scope without Worker admission.
func NewWorkerFactory(
	b bus.Bus,
	admission Admission,
	registry *forge_sandbox.Registry,
	consent forge_sandbox.PolicyConsent,
) *Factory {
	return &Factory{
		bus:       b,
		admission: admission,
		registry:  registry,
		consent:   consent,
	}
}

// SetMountResolver lets sandboxes use roots, UnixFS mounts and cache mounts that
// mounts opens. Call it before the factory is registered. Without it the backend
// refuses such a sandbox.
func (f *Factory) SetMountResolver(mounts forge_sandbox.MountResolver) {
	f.mounts = mounts
}

// GetConfigID returns the configuration ID for the sandbox controller.
func (f *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the unique ID for the sandbox controller.
func (f *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig returns an empty Config instance for unmarshaling.
func (f *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct instantiates a unified sandbox ExecController.
func (f *Factory) Construct(
	_ context.Context,
	conf config.Config,
	opts controller.ConstructOpts,
) (controller.Controller, error) {
	ctrl := NewController(opts.GetLogger(), f.bus, conf.(*Config), f.admission, f.registry, f.consent)
	ctrl.mounts = f.mounts
	return ctrl, nil
}

// GetVersion returns the version of the sandbox controller.
func (f *Factory) GetVersion() controller.Version {
	return Version
}

// _ is a type assertion
var _ controller.Factory = (*Factory)(nil)
