package core_unixfs_linkedfolder

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	unixfs_linkedfolder "github.com/s4wave/spacewave/sdk/unixfs/linkedfolder"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		unixfs_linkedfolder.ConfigID,
		Version,
		func() *unixfs_linkedfolder.Config {
			return &unixfs_linkedfolder.Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *unixfs_linkedfolder.Config) (controller.Controller, error) {
			return NewController(le, b, cc), nil
		},
	)
}
