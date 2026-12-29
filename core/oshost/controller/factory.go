//go:build !js

package oshost_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/oshost"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the Space-scoped OS services host controller factory for
// a Device Session bus. rootBus resolves the daemon's long-lived mounted
// SpaceResource, and policy enforces local DevicePolicy consent.
func NewFactory(sessionBus, rootBus bus.Bus, policy *device_policy.PolicyStore) controller.Factory {
	return bus.NewBusFactory(
		sessionBus,
		oshost.ConfigID,
		controllerVersion,
		func() *oshost.Config {
			return &oshost.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, conf *oshost.Config) (controller.Controller, error) {
			return NewController(le, b, rootBus, policy, conf.GetSpaceId())
		},
	)
}
