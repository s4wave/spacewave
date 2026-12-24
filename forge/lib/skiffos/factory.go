package forge_lib_skiffos

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory. Its builds use the host access
// this process's environment grants.
func NewFactory() controller.Factory {
	host := forge_hostaccess.FromEnv()
	return bus.NewBusFactory(
		nil,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, _ bus.Bus, cc *Config) (controller.Controller, error) {
			return NewController(le, cc, host), nil
		},
	)
}

// AddFactories adds the factory to an existing static resolver.
func AddFactories(sr *static.Resolver) {
	sr.AddFactory(NewFactory())
}
