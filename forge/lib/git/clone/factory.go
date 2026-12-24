//go:build !tinygo

package forge_lib_git_clone

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory. Its clones use the host access this
// process's environment grants.
func NewFactory(b bus.Bus) controller.Factory {
	host := forge_hostaccess.FromEnv()
	return bus.NewBusFactory(
		b,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			// Construct the controller.
			return NewController(le, b, cc, host), nil
		},
	)
}
