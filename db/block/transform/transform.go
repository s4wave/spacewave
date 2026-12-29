package block_transform

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
)

// StepFactory constructs transform steps.
type StepFactory interface {
	// GetConfigID returns the unique config ID for the transform step.
	GetConfigID() string
	// ConstructConfig constructs an instance of the transform configuration.
	ConstructConfig() config.Config
	// ConstructMockConfig constructs an instance of the transform configuration for testing.
	ConstructMockConfig() []config.Config
	// Construct constructs the associated transform step given configuration.
	Construct(config.Config, controller.ConstructOpts) (Step, error)
}

// Step is a constructed transform step.
// Note: the step functions must be concurrency-safe.
type Step interface {
	// EncodeBlock encodes the block according to the config.
	// May reuse the same byte slice if possible.
	EncodeBlock([]byte) ([]byte, error)
	// DecodeBlock decodes the block according to the config.
	// May reuse the same byte slice if possible.
	DecodeBlock([]byte) ([]byte, error)
}

// ReadOnlyEncodeStep is implemented by a Step whose EncodeBlock never modifies
// its input slice in place.
type ReadOnlyEncodeStep interface {
	Step
	// ReadOnlyEncodeBlock reports whether EncodeBlock leaves its input bytes
	// untouched.
	ReadOnlyEncodeBlock() bool
}
