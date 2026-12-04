package block_store_rpc_server_bucket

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
		func(_ *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			// Construct the controller.
			return NewController(b, cc), nil
		},
	)
}
