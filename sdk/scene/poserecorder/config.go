// Package s4wave_poserecorder is the pose recorder Flowgraph node: it stores
// a pose track's poses in a timeseries object, within a tolerance per series.
package s4wave_poserecorder

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ConfigID identifies the pose recorder controller configuration.
const ConfigID = "spacewave/scene/pose-recorder"

// Default tolerances of a recorder that sets none.
const (
	// DefaultPositionTolerance is 1 mm.
	DefaultPositionTolerance = 0.001
	// DefaultAngleTolerance is 0.1 degrees.
	DefaultAngleTolerance = 0.1
)

// Validate requires the World, the object, the Device, a pose track that
// names its Device when one is connected, and tolerances that are not
// negative.
func (c *Config) Validate() error {
	// Require the World, the object and the Device.
	if c.GetEngineId() == "" {
		return world.ErrEmptyEngineID
	}
	if c.GetObjectKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "timeseries")
	}
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer")
	}

	// Require a pose track that names its Device, when one is connected.
	if in := c.GetInput(); in.SizeVT() != 0 {
		if _, err := peer.IDB58Decode(in.GetRemotePeerId()); err != nil {
			return errors.Wrap(err, "input peer")
		}
		if err := protocol.ID(in.GetProtocolId()).Validate(); err != nil {
			return errors.Wrap(err, "input")
		}
	}

	// Require tolerances a fit can keep.
	if !(c.GetPositionTolerance() >= 0) || !(c.GetAngleTolerance() >= 0) {
		return errors.New("tolerances must not be negative")
	}
	return nil
}

// Tolerances returns the position tolerance in meters and the angle
// tolerance in degrees, with the defaults for those unset.
func (c *Config) Tolerances() (position, angle float64) {
	position, angle = c.GetPositionTolerance(), c.GetAngleTolerance()
	if position == 0 {
		position = DefaultPositionTolerance
	}
	if angle == 0 {
		angle = DefaultAngleTolerance
	}
	return position, angle
}

// GetConfigID returns the pose recorder controller's configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other runs the same recorder.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
