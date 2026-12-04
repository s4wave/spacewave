package space_world_replica_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	space_world_replica "github.com/s4wave/spacewave/core/space/world/replica"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		space_world_replica.ConfigID,
		Version,
		func() *space_world_replica.Config {
			return &space_world_replica.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *space_world_replica.Config) (controller.Controller, error) {
			return NewController(le, b, cc)
		},
	)
}
