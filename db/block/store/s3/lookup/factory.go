package block_store_s3_lookup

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
		func(le *logrus.Entry, _ bus.Bus, cc *Config) (controller.Controller, error) {
			// Construct the controller.
			return NewController(le, cc, nil), nil
		},
	)
}
