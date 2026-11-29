package core_tagdetector

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
)

// Factory constructs detector controllers on a Session bus.
type Factory struct {
	// b is the Session bus.
	b bus.Bus
}

// NewFactory builds a detector factory for the Session bus.
func NewFactory(b bus.Bus) *Factory {
	return &Factory{b: b}
}

// GetConfigID returns the configuration ID the factory accepts.
func (f *Factory) GetConfigID() string {
	return s4wave_tagdetector.ConfigID
}

// GetControllerID returns the detector controller ID.
func (f *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs an empty detector configuration.
func (f *Factory) ConstructConfig() config.Config {
	return &s4wave_tagdetector.Config{}
}

// Construct builds the detector controller for a config.
func (f *Factory) Construct(_ context.Context, conf config.Config, opts controller.ConstructOpts) (controller.Controller, error) {
	le := opts.GetLogger().WithField("controller", ControllerID)
	return NewController(le, f.b, conf.(*s4wave_tagdetector.Config)), nil
}

// GetVersion returns the detector controller version.
func (f *Factory) GetVersion() controller.Version {
	return Version
}

// _ is a type assertion.
var _ controller.Factory = (*Factory)(nil)
