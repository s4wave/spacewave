//go:build !js

package remoteshell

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
		deviceRemoteShellControllerVersion,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, conf *Config) (controller.Controller, error) {
			return newController(le, b, conf.GetSpaceId()), nil
		},
	)
}
