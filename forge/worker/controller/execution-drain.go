package worker_controller

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	exec_controller "github.com/s4wave/spacewave/forge/execution/controller"
)

// WaitExecutionsCanceled waits until no directive on b asks for an Execution
// controller of the Worker at workerKey in the World engineID. Call it after
// releasing the Worker controller, whose release does not wait for the
// controllers its trackers asked for. Each Execution controller runs under the
// context of its directive, so all of them are canceled once this returns nil:
// a runtime that stops afterward cannot settle its Execution.
func WaitExecutionsCanceled(ctx context.Context, b bus.Bus, engineID, workerKey string) error {
	for {
		// Take the change channel before reading the directives it covers.
		changed := b.GetDirectivesWaitCh()
		if !hasExecutionDirective(b.GetDirectives(), engineID, workerKey) {
			return nil
		}

		// Wait for a directive to end.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// hasExecutionDirective reports whether dirs asks for an Execution controller
// of workerKey in the World engineID.
func hasExecutionDirective(dirs []directive.Instance, engineID, workerKey string) bool {
	return slices.ContainsFunc(dirs, func(di directive.Instance) bool {
		conf, ok := loadedConfig(di.GetDirective()).(*exec_controller.Config)
		return ok && conf.GetEngineId() == engineID && conf.GetWorkerObjectKey() == workerKey
	})
}

// loadedConfig returns the config of the controller that dir asks for, or nil.
// Loading a controller takes one directive to resolve its factory and another
// to run it.
func loadedConfig(dir directive.Directive) config.Config {
	switch d := dir.(type) {
	case resolver.LoadControllerWithConfig:
		return d.GetLoadControllerConfig()
	case loader.ExecController:
		return d.GetExecControllerConfig()
	}
	return nil
}
