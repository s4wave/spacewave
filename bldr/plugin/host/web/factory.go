package plugin_host_web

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
			return &Config{PlatformId: defaultWebHostPlatformID}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			hostCtrl, _, err := NewWebHostController(le, b, cc)
			if err != nil {
				return nil, err
			}
			return hostCtrl, nil
		},
	)
}
