package link_establish_controller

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
			// Decode the peers the link controller will establish.
			peers, err := cc.ParsePeerIDs()
			if err != nil {
				return nil, err
			}

			// Decode the source peer used to establish the configured links.
			srcPeerID, err := cc.ParseSrcPeerId()
			if err != nil {
				return nil, err
			}

			// Construct the link establishment controller.
			return NewController(b, le, peers, srcPeerID), nil
		},
	)
}
