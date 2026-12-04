package os_system_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	os_system "github.com/s4wave/spacewave/os/system"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		os_system.ConfigID,
		Version,
		func() *os_system.Config {
			return &os_system.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *os_system.Config) (controller.Controller, error) {
			return NewController(le, b, cc), nil
		},
	)
}
