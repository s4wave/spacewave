package core_tagdetector

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		s4wave_tagdetector.ConfigID,
		Version,
		func() *s4wave_tagdetector.Config {
			return &s4wave_tagdetector.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *s4wave_tagdetector.Config) (controller.Controller, error) {
			return NewController(le, b, cc), nil
		},
	)
}
