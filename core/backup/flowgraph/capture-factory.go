package backup_flowgraph

import (
	"context"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// CaptureFactory constructs CaptureController instances for the standing Mac
// backup Flowgraph capture Step.
type CaptureFactory struct {
	// engine is the Personal Backup Space World engine.
	engine world.Engine
	// executor runs single-flight Mac backup passes.
	executor *CaptureExecutor
}

// NewCaptureFactory constructs a CaptureFactory bound to engine and executor.
func NewCaptureFactory(engine world.Engine, executor *CaptureExecutor) (*CaptureFactory, error) {
	if engine == nil {
		return nil, ErrEngineRequired
	}
	if executor == nil {
		return nil, ErrRunnerRequired
	}
	return &CaptureFactory{
		engine:   engine,
		executor: executor,
	}, nil
}

// GetConfigID returns the controller configuration ID handled by CaptureFactory.
func (f *CaptureFactory) GetConfigID() string {
	return CaptureControllerConfigID
}

// ConstructConfig constructs an empty CaptureConfig ready for unmarshaling.
func (f *CaptureFactory) ConstructConfig() config.Config {
	return &CaptureConfig{}
}

// Construct builds a CaptureController for conf.
func (f *CaptureFactory) Construct(
	_ context.Context,
	conf config.Config,
	opts controller.ConstructOpts,
) (controller.Controller, error) {
	// Type-assert CaptureConfig and resolve a non-nil logger.
	cc, ok := conf.(*CaptureConfig)
	if !ok {
		return nil, errors.Errorf("unexpected config type %T for %s", conf, CaptureControllerConfigID)
	}
	le := opts.GetLogger()
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}

	// Build the capture Step controller wired to engine and executor.
	return NewCaptureController(le, f.engine, f.executor, cc), nil
}

// GetVersion returns the factory version.
func (f *CaptureFactory) GetVersion() controller.Version {
	return captureControllerVersion
}

// _ is a type assertion.
var _ controller.Factory = (*CaptureFactory)(nil)
