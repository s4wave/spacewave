package core_poserecorder

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	s4wave_poserecorder "github.com/s4wave/spacewave/sdk/scene/poserecorder"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		s4wave_poserecorder.ConfigID,
		Version,
		func() *s4wave_poserecorder.Config {
			return &s4wave_poserecorder.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *s4wave_poserecorder.Config) (controller.Controller, error) {
			return NewController(le, b, cc), nil
		},
	)
}
