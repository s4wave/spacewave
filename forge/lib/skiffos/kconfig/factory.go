package forge_lib_skiffos_kconfig

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the Forge controller factory for native SkiffOS Kconfig solving.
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

// AddFactories registers the native Kconfig controller factory on sr.
func AddFactories(sr *static.Resolver) {
	sr.AddFactory(NewFactory())
}
