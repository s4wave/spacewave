package world

import (
	"context"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
)

// EngineConfig configures a controller that serves a World engine on the bus
// under its engine ID.
type EngineConfig interface {
	config.Config
	// GetEngineId returns the ID the controller serves its engine under.
	GetEngineId() string
}

// StartEngine loads the controller conf configures, which must implement
// Controller, and returns an Engine that uses the engine it serves. The Engine
// follows each engine the controller serves, across the loader's restarts of a
// failed run and replacements within one run, so a caller never holds a retired
// engine. While the reference is held, the Engine never uses another controller
// with the same engine ID: the one of an earlier StartEngine stays on the bus
// for a moment after its release, and a write to its engine would end with
// ErrDurabilityUnknown.
//
// Release the reference to stop the controller. The Engine then looks its
// successor up on the bus by engine ID, so a caller that waits for the outcome
// of a commit learns it from the engine a remount starts. A process that is
// about to close the storage the engine runs on calls the reference's Stop
// first.
//
// StartEngine waits for the first engine and returns the startup error the
// controller reports for it. factory constructs the controller when set.
// Otherwise the bus resolves the factory by config ID. ctx bounds the Engine.
//
// The returned Engine implements only Engine. Assert an optional interface of
// the served engine, such as the Space engine's SetRetainedRoot, inside
// AccessEngine.
func StartEngine(
	ctx context.Context,
	b bus.Bus,
	conf EngineConfig,
	factory controller.Factory,
) (*BusEngine, *EngineReference, error) {
	// Require a valid config that declares its engine ID.
	if err := conf.Validate(); err != nil {
		return nil, nil, err
	}
	engineID := conf.GetEngineId()
	if engineID == "" {
		return nil, nil, ErrEmptyEngineID
	}

	// Load the controller and track the run the loader keeps.
	var load directive.Directive = resolver.NewLoadControllerWithConfig(conf)
	if factory != nil {
		load = loader.NewExecController(factory, conf)
	}
	runs := ccontainer.NewCContainer[*engineRun](nil)
	loadInst, ref, err := b.AddDirective(ctx, load, trackEngineRuns(runs))
	if err != nil {
		return nil, nil, err
	}

	// Wait for its first engine.
	held, unhold := context.WithCancel(context.Background())
	started := &EngineReference{bus: b, conf: conf, load: loadInst, ref: ref, runs: runs, unhold: unhold}
	eng := NewRefCountEngine(ctx, true, newStartedEngineResolver(held, runs, NewBusEngineResolver(b, engineID)))
	if _, err := eng.GetSeqno(ctx); err != nil {
		started.Release()
		return nil, nil, err
	}
	return eng, started, nil
}

// EngineReference holds the controller of a StartEngine call.
type EngineReference struct {
	// bus runs the controller.
	bus bus.Bus
	// conf is the controller's configuration.
	conf config.Config
	// load is the controller's directive.
	load directive.Instance
	// ref holds load.
	ref directive.Reference
	// runs holds the controller's current run, or nil between runs.
	runs *ccontainer.CContainer[*engineRun]
	// unhold tells the Engine that ref is released.
	unhold context.CancelFunc
	// ended is set by the first Stop or Release.
	ended atomic.Bool
}

// Release releases the controller and sends the Engine to its successor. The
// controller stops after Release returns, once no other reference holds it.
func (r *EngineReference) Release() {
	r.ended.Store(true)
	r.ref.Release()
	r.unhold()
}

// Stop ends the controller's current run, waits until it returned, and releases
// the reference. The engine's own shutdown, such as a Space World's save of its
// last position, finishes while the storage it runs on is still open. Canceling
// a bus ends the engine and its storage together, so a process that closes its
// bus calls Stop first. Every other holder of the same controller loses it too.
//
// Stop waits for each read in progress on the engine, so end the readers'
// contexts before it, or a long scan holds it up.
//
// A run the loader starts again meanwhile, after one that failed, may outlive
// Stop by the time it takes to end.
//
// A StartEngine after Stop returned gets a new run. One that begins during Stop
// may join the load Stop ends, and then wait until its context ends. Stop does
// nothing after an earlier Stop or Release.
func (r *EngineReference) Stop() {
	// End a load once, since a later one may have the same configuration.
	if r.ended.Swap(true) {
		return
	}

	// Remove the running controller before the release, which would end the run
	// in the background, where nothing here could wait for it.
	if run := r.runs.GetValue(); run != nil {
		r.bus.RemoveController(run.ctrl)
	}

	// Close the directives of the load. The loader never runs a removed
	// controller again, and the bus releases the inner directive of a load by
	// configuration in the background, so an equal load that came first would
	// join it and wait forever.
	for _, inst := range r.bus.GetDirectives() {
		exec, ok := inst.GetDirective().(loader.ExecController)
		if ok && r.conf.EqualsConfig(exec.GetExecControllerConfig()) {
			inst.Close()
		}
	}
	r.load.Close()
	r.Release()
}

// engineRun is one run of the controller a StartEngine call loaded.
type engineRun struct {
	// id identifies the run among the directive's values.
	id uint32
	// ctrl is the running controller.
	ctrl controller.Controller
}

// trackEngineRuns returns a handler that keeps the current run in runs, or nil
// between runs.
func trackEngineRuns(runs *ccontainer.CContainer[*engineRun]) directive.ReferenceHandler {
	return bus.NewCallbackHandler(
		func(av directive.AttachedValue) {
			// Skip the value that reports a failed run.
			val, _ := av.GetValue().(loader.ExecControllerValue)
			if val != nil && val.GetController() != nil {
				runs.SetValue(&engineRun{id: av.GetValueID(), ctrl: val.GetController()})
			}
		},
		func(av directive.AttachedValue) {
			runs.SwapValue(func(run *engineRun) *engineRun {
				if run != nil && run.id == av.GetValueID() {
					return nil
				}
				return run
			})
		},
		func() { runs.SetValue(nil) },
	)
}

// newStartedEngineResolver returns a resolver of the engine the current run of
// runs serves until held ends, and of what successor resolves after that.
func newStartedEngineResolver(held context.Context, runs *ccontainer.CContainer[*engineRun], successor EngineResolver) EngineResolver {
	return func(ctx context.Context, released func()) (*Engine, func(), error) {
		// Leave the runs once the controller is released.
		if held.Err() != nil {
			return successor(ctx, released)
		}

		// End the hold on a run's engine with held.
		runsCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(held, cancel)
		eng, release, err := acquireRunEngine(runsCtx, runs, released)
		if err == nil {
			return &eng, func() {
				release()
				stop()
				cancel()
			}, nil
		}

		// The controller may have been released during the wait.
		stop()
		cancel()
		if held.Err() != nil {
			return successor(ctx, released)
		}
		return nil, nil, err
	}
}

// acquireRunEngine holds the engine the current run of runs serves. It reports
// the engine released once ctx or the run ends, or the run replaces it.
func acquireRunEngine(ctx context.Context, runs *ccontainer.CContainer[*engineRun], released func()) (Engine, func(), error) {
	for {
		run, err := runs.WaitValue(ctx, nil)
		if err != nil {
			return nil, nil, err
		}
		eng, release, err := run.acquire(ctx, runs, released)
		if err == nil {
			return eng, release, nil
		}

		// A run that ended before it served leaves the wait to the next one.
		if ctx.Err() != nil || runs.GetValue() == run {
			return nil, nil, err
		}
	}
}

// acquire waits for the engine the run serves and holds it until release is
// called. It calls released once when the run ends or stops serving the engine,
// unless release came first.
func (r *engineRun) acquire(ctx context.Context, runs *ccontainer.CContainer[*engineRun], released func()) (Engine, func(), error) {
	// Require a controller that serves an engine.
	ctrl, ok := r.ctrl.(Controller)
	if !ok {
		return nil, nil, errors.Errorf("controller %s serves no world engine", r.ctrl.GetControllerInfo().GetId())
	}

	// End every wait below with the run.
	runCtx, cancel := context.WithCancel(ctx)
	go func() {
		_, _ = runs.WaitValueChange(runCtx, r, nil)
		cancel()
	}()

	// Hold the engine, when the controller can replace it within a run.
	var eng Engine
	var err error
	drop := func() {}
	replacing, canReplace := ctrl.(ReplacingController)
	if canReplace {
		eng, drop, err = replacing.AcquireWorldEngine(runCtx)
	} else {
		eng, err = ctrl.GetWorldEngine(runCtx)
	}
	if err != nil {
		cancel()
		return nil, nil, err
	}

	// Report the end of the engine, or of the run that serves it.
	var done atomic.Bool
	go func() {
		if !canReplace || replacing.WaitWorldEngineReplaced(runCtx, eng) != nil {
			<-runCtx.Done()
		}
		if !done.Swap(true) {
			released()
		}
	}()
	return eng, func() {
		done.Store(true)
		cancel()
		drop()
	}, nil
}

// AccessEngine calls cb with the engine that serves eng. When eng resolves its
// engine on demand, as a BusEngine does, cb runs with the current engine under
// a context canceled when that engine is replaced, and runs again with its
// successor, also when cb returns world.ErrEngineRetired from a retired one.
func AccessEngine(ctx context.Context, eng Engine, cb func(ctx context.Context, eng Engine) error) error {
	rc, ok := eng.(*RefCountEngine)
	if !ok {
		return cb(ctx, eng)
	}
	return rc.access(ctx, func(ctx context.Context, val *Engine) error {
		return AccessEngine(ctx, *val, cb)
	})
}

// _ is a type assertion
var _ directive.Reference = (*EngineReference)(nil)
