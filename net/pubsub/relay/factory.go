package pubsub_relay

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
			// Resolve the relay configuration and logger from controller construction.
			// Decode the relay peer identity before constructing its controller.
			peerID, err := cc.ParsePeerID()
			if err != nil {
				return nil, err
			}
			return NewController(b, le, peerID, cc.GetTopicIds()), nil
		},
	)
}
