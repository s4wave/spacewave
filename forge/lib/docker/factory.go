package forge_lib_docker

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
)

// Factory constructs a docker controller.
type Factory struct {
	// bus is the controller bus.
	bus bus.Bus
	// admission belongs to the Worker that registered this factory.
	admission Admission
	// host is the host access that Worker grants.
	host *forge_hostaccess.Policy
}

// NewWorkerFactory binds Docker execution to one Worker's admission and the
// host access it grants. A nil host grants none.
//
// The name differs from NewFactory on purpose: Bldr bundles every package that
// declares NewFactory as a bus-level factory, but this one is registered only by
// the Worker that owns the admission.
func NewWorkerFactory(bus bus.Bus, admission Admission, host *forge_hostaccess.Policy) *Factory {
	return &Factory{bus: bus, admission: admission, host: host}
}

// GetConfigID returns the configuration ID for the controller.
func (t *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the unique ID for the controller.
func (t *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs an instance of the controller configuration.
func (t *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct constructs the associated controller given configuration.
func (t *Factory) Construct(
	ctx context.Context,
	conf config.Config,
	opts controller.ConstructOpts,
) (controller.Controller, error) {
	return NewController(opts.GetLogger(), t.bus, conf.(*Config), t.admission, t.host), nil
}

// GetVersion returns the version of this controller.
func (t *Factory) GetVersion() controller.Version {
	return Version
}

// _ is a type assertion
var _ controller.Factory = (*Factory)(nil)
