package core_timelinerunner

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the standing timeline-runner controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		s4wave_timeline_runner.ConfigID,
		Version,
		func() *s4wave_timeline_runner.Config {
			return &s4wave_timeline_runner.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *s4wave_timeline_runner.Config) (controller.Controller, error) {
			return NewController(le, b, cc), nil
		},
	)
}
