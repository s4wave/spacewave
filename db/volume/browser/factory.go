//go:build js

package volume_browser

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	"github.com/s4wave/spacewave/db/volume"
	vc "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/sirupsen/logrus"
)

// Factory constructs a browser volume.
type Factory struct {
	// bus is the controller bus.
	bus bus.Bus
}

// NewFactory builds a browser volume factory.
func NewFactory(bus bus.Bus) *Factory {
	return &Factory{bus: bus}
}

// GetConfigID returns the unique ID for the config.
func (t *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the unique ID for the controller.
func (t *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs an instance of the controller configuration.
func (t *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct constructs the volume controller for conf.
func (t *Factory) Construct(
	ctx context.Context,
	conf config.Config,
	opts controller.ConstructOpts,
) (controller.Controller, error) {
	cc := conf.(*Config)
	return vc.NewController(
		opts.GetLogger(),
		cc.GetVolumeConfig(),
		t.bus,
		controller.NewInfo(ControllerID, Version, "browser@"+cc.GetName()),
		func(ctx context.Context, le *logrus.Entry) (volume.Volume, error) {
			// Open the volume, upgrading its stored format when older.
			vol, err := NewVolume(ctx, cc)
			if err != nil {
				return nil, err
			}

			// Log the format the volume opened at, which the upgrade test reads.
			from, upgraded := vol.FormatUpgrade()
			atInfo(le).Infof("format-probe: browser volume %s format=%d upgraded=%v from=%d", cc.GetName(), store_kvkey.FormatVersion, upgraded, from)
			return vol, nil
		},
	), nil
}

// GetVersion returns the version of this controller.
func (t *Factory) GetVersion() controller.Version {
	return Version
}

// atInfo returns le, or a copy that logs at Info when le's logger is set
// above Info. Release runtimes log at Warn, and the browser volume opens in
// the runtime on some platforms, so the format record would otherwise be
// dropped there. The copy shares le's output, formatter and fields.
func atInfo(le *logrus.Entry) *logrus.Entry {
	// Keep le when it already logs at Info.
	if le.Logger.IsLevelEnabled(logrus.InfoLevel) {
		return le
	}

	// Copy the logger at the default Info level.
	l := logrus.New()
	l.SetOutput(le.Logger.Out)
	l.SetFormatter(le.Logger.Formatter)
	return logrus.NewEntry(l).WithFields(le.Data)
}

// _ is a type assertion
var _ controller.Factory = (*Factory)(nil)
