//go:build !js

package oshost

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the Space-scoped OS services host controller factory for
// a Device Session bus. rootBus resolves the daemon's long-lived mounted
// SpaceResource, and policy enforces local DevicePolicy consent.
func NewFactory(sessionBus, rootBus bus.Bus, policy *device_policy.PolicyStore) controller.Factory {
	return bus.NewBusFactory(
		sessionBus,
		ConfigID,
		controllerVersion,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, conf *Config) (controller.Controller, error) {
			return NewController(le, b, rootBus, policy, conf.GetSpaceId())
		},
	)
}
