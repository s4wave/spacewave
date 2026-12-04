package bifrost_api_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the API controller.
const ControllerID = "bifrost/daemon/api"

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
			// Construct the API controller.
			return NewController(
				le,
				b,
				cc.GetListenAddr(),
				cc,
			), nil
		},
	)
}
