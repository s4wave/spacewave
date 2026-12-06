//go:build !js

package sshdelegate

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the delegated SSH client controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		ConfigID,
		sshDelegateControllerVersion,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, _ *Config) (controller.Controller, error) {
			return newController(le, b, NewBusSessionRunner(b)), nil
		},
	)
}
