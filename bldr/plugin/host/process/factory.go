//go:build !js

package plugin_host_process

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
			// Read the logger and cast the config.
			// Construct the process host controller.
			hostCtrl, _, err := NewProcessHostController(le, b, cc)
			if err != nil {
				return nil, err
			}
			return hostCtrl, nil
		},
	)
}
