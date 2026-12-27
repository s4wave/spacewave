//go:build !tinygo

package execution_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory. Its controllers share the claim
// renewals and reclaim slots of each Worker.
func NewFactory(b bus.Bus) controller.Factory {
	// Share one set of claimWorkers between the factory's controllers.
	workers := newClaimWorkers(b)

	// Construct each controller from its config.
	return bus.NewBusFactory(
		b,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			return newController(le, b, cc, workers), nil
		},
	)
}
