package world_block_engine

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/sirupsen/logrus"
)

// ControllerID identifies the block graph engine controller.
const ControllerID = "hydra/world/block/engine"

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
			sfs := transform_all.BuildFactorySet()
			// Construct the controller.
			return NewController(le, b, cc, sfs)
		},
	)
}
