package forge_lib_skiffos_update

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory() controller.Factory {
	return bus.NewBusFactory(
		nil,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, _ bus.Bus, cc *Config) (controller.Controller, error) {
			return NewController(le, cc), nil
		},
	)
}

// AddFactories adds the factory to an existing static resolver.
func AddFactories(sr *static.Resolver) {
	sr.AddFactory(NewFactory())
}
