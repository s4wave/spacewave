package auth_method_password

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	auth_method_controller "github.com/s4wave/spacewave/auth/method/controller"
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
		func(le *logrus.Entry, b bus.Bus, _ *Config) (controller.Controller, error) {
			return auth_method_controller.NewController(
				le,
				b,
				NewMethod,
				MethodID,
				Version,
			), nil
		},
	)
}
