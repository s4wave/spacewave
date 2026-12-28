package os_devimage_build

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory. The Steps download over HTTPS from
// public hosts. Generated plugin and CLI entrypoints call it without arguments.
func NewFactory() controller.Factory {
	return NewFetchFactory(nil)
}

// NewFetchFactory builds the controller factory with Steps that download
// through fetch, or over HTTPS from public hosts when it is nil.
func NewFetchFactory(fetch os_devimage.FetchFunc) controller.Factory {
	return bus.NewBusFactory(
		nil,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, _ bus.Bus, cc *Config) (controller.Controller, error) {
			return NewController(le, cc, fetch), nil
		},
	)
}

// AddFactories adds the factory to an existing static resolver.
func AddFactories(sr *static.Resolver) {
	sr.AddFactory(NewFactory())
}
