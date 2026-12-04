package peer_controller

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
			// Select the peer configuration and controller construction logger.
			// Parse the configured peer before constructing its controller.
			confPeer, err := cc.ParseToPeer()
			if err != nil {
				return nil, err
			}
			return NewController(le, confPeer), nil
		},
	)
}
