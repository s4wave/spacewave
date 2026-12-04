package unixfs_access_http

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			// le := le
			pathRe, err := cc.ParsePathRe()
			if err != nil {
				return nil, err
			}
			// Construct the controller.
			return NewController(
				b,
				controller.NewInfo(ControllerID, Version, "exposes unixfs to http"),
				cc.GetMatchPathPrefixes(),
				cc.GetStripPathPrefix(),
				pathRe,
				cc.GetUnixfsId(),
				cc.GetUnixfsPrefix(),
				cc.GetUnixfsHttpPrefix(),
				cc.GetNotFoundIfIdle(),
			), nil
		},
	)
}
