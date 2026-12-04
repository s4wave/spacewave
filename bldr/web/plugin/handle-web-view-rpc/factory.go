package bldr_web_plugin_handle_web_view_rpc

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
			// Validate the controller configuration.
			if err := cc.Validate(); err != nil {
				return nil, err
			}

			// Construct the controller instance.
			return NewController(le, b, cc), nil
		},
	)
}
