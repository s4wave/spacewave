package stream_forwarding

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the forwarding controller.
const ControllerID = "bifrost/stream/forwarding"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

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
			// Construct the controller.
			return NewController(le, b, cc)
		},
	)
}
