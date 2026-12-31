// Package flowgraph_run drives the Steps of a Flowgraph run on a Forge Job.
package flowgraph_run

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/backoff"
	cbackoff "github.com/aperturerobotics/util/backoff/cbackoff"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "flowgraph/run"

// Controller drives one run object. It watches the run and the Tasks of its
// running activations, and advances the run in one World transaction per
// change: it routes each completed activation and starts each ready Step.
type Controller struct {
	// le is the root logger.
	le *logrus.Entry
	// bus resolves the object types of event sources.
	bus bus.Bus
	// conf is the config.
	conf *Config
	// engine is the World engine holding the run.
	engine *world.BusEngine
	// loop watches the run object.
	loop *world_control.WatchLoop
	// retry paces the passes after a failed one. Only the loop uses it.
	retry cbackoff.BackOff
	// retryTimer wakes the loop for the next of them, or is nil. Only the loop
	// uses it.
	retryTimer *time.Timer
	// tasks watches the Task of each running activation.
	tasks *keyed.Keyed[string, *taskWatcher]
	// gates watches each FlowgraphGate referenced by the run's Steps.
	gates *keyed.Keyed[string, *gateWatcher]
	// sources reads the events of each event-source node of the standing run.
	sources *keyed.Keyed[eventSourceKey, *eventSourceWatcher]
	// pruneCh coalesces event-driven background standing-run Task prune triggers.
	pruneCh chan struct{}
	// lastPruneTriggerSeq tracks NextActivationSeq at the last background prune trigger.
	lastPruneTriggerSeq uint64
}

// NewController constructs a run controller.
func NewController(le *logrus.Entry, b bus.Bus, conf *Config) *Controller {
	// Construct the engine handle and the run, task, gate, and source watchers.
	c := &Controller{
		le:      le,
		bus:     b,
		conf:    conf,
		engine:  world.NewBusEngine(nil, b, conf.GetEngineId()),
		retry:   (&backoff.Backoff{}).Construct(),
		pruneCh: make(chan struct{}, 1),
	}
	c.loop = world_control.NewWatchLoop(
		le.WithField("object-loop", "flowgraph-run"),
		conf.GetObjectKey(),
		c.processState,
	)
	c.tasks = keyed.NewKeyedWithLogger(
		c.newTaskWatcher,
		le,
		keyed.WithRetry[string, *taskWatcher](&backoff.Backoff{}),
	)
	c.gates = keyed.NewKeyedWithLogger(
		c.newGateWatcher,
		le,
		keyed.WithRetry[string, *gateWatcher](&backoff.Backoff{}),
	)
	c.sources = keyed.NewKeyedWithLogger(
		c.newEventSourceWatcher,
		le,
		keyed.WithRetry[eventSourceKey, *eventSourceWatcher](&backoff.Backoff{}),
	)
	return c
}

// StartControllerWithConfig starts a run controller and waits for it to run.
// Release the returned reference to stop the controller.
func StartControllerWithConfig(
	ctx context.Context,
	b bus.Bus,
	conf *Config,
) (*Controller, directive.Reference, error) {
	ctrl, _, ref, err := loader.WaitExecControllerRunningTyped[*Controller](
		ctx,
		b,
		resolver.NewLoadControllerWithConfig(conf),
		nil,
	)
	return ctrl, ref, err
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "flowgraph run controller")
}

// Execute watches the run until the context ends. The Task and event source
// watchers share the context and stop with it.
func (c *Controller) Execute(ctx context.Context) error {
	// Bind the Task, gate, and event-source watchers and the World engine to ctx.
	c.tasks.SetContext(ctx, true)
	c.gates.SetContext(ctx, true)
	c.sources.SetContext(ctx, true)
	c.engine.SetContext(ctx)

	// Drain any historical completed activation Tasks in the background so
	// startup never blocks on prior run history, then run opt-in settled Task
	// pruning on startup and whenever activation progress crosses the trigger stride.
	var historyWg sync.WaitGroup
	historyWg.Go(func() {
		c.retireCompletedHistory(ctx)
		c.runStandingPruneLoop(ctx)
	})
	defer historyWg.Wait()

	// Watch the run object until the context ends.
	defer c.stopRetry()
	err := c.loop.Execute(ctx, world.NewEngineWorldState(c.engine, true))
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return err
}

// processState advances the run and watches what it is waiting on. After an
// error it schedules another pass, since the cause may pass without a change to
// the World, as when a block that a completion needs arrives late.
func (c *Controller) processState(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	obj world.ObjectState,
	rootRef *bucket.ObjectRef,
	rev uint64,
) (bool, error) {
	// Wait for the run object to exist.
	c.stopRetry()
	if obj == nil {
		le.Debug("run object does not exist, waiting")
		c.tasks.SyncKeys(nil, true)
		c.gates.SyncKeys(nil, true)
		c.sources.SyncKeys(nil, true)
		return true, nil
	}

	// Advance the run, and try again later when that fails.
	if err := c.advanceRun(ctx, ws); err != nil {
		if delay := c.retry.NextBackOff(); delay != backoff.Stop {
			//gostyle:timer backoff
			c.retryTimer = time.AfterFunc(delay, c.loop.Wake)
		}
		return true, err
	}
	c.retry.Reset()
	return true, nil
}

// stopRetry stops a scheduled pass, which the current one replaces.
func (c *Controller) stopRetry() {
	if c.retryTimer != nil {
		c.retryTimer.Stop()
		c.retryTimer = nil
	}
}

// advanceRun advances the run in one transaction, then watches the Tasks, gates
// and event sources it is waiting on.
func (c *Controller) advanceRun(ctx context.Context, ws world.WorldState) error {
	// Advance the run atomically.
	var (
		running      []string
		standing     bool
		nextSeqAfter uint64
	)
	err := world.ExecTransaction(ctx, c.engine, true, func(ctx context.Context, tx world.WorldState) error {
		// Advance the run first, then read what pruning needs from it.
		var err error
		running, err = advance(ctx, tx, c.conf.GetObjectKey())
		if err != nil {
			return err
		}
		if pruneStandingTasksEnabled() {
			runObj, runBody, err := readRunBody(ctx, tx, c.conf.GetObjectKey())
			world.ReleaseObjectState(runObj)
			if err != nil {
				return err
			}
			standing = runBody.GetStanding()
			nextSeqAfter = runBody.GetNextActivationSeq()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if standing {
		c.maybeTriggerStandingPrune(nextSeqAfter)
	}

	// Collect the gates of the run and its active child runs. Reading them
	// through ws also makes the loop wake when a child run changes by itself,
	// as when its owner resumes it.
	gateKeys, err := watchedGateKeys(ctx, ws, c.conf.GetObjectKey())
	if err != nil {
		return err
	}

	// Watch exactly the Tasks of the running activations and referenced gates.
	c.tasks.SyncKeys(running, true)
	c.gates.SyncKeys(gateKeys, true)

	// Read the events of each event-source node of a standing run.
	sources, err := eventSourceKeys(ctx, ws, c.conf.GetObjectKey())
	if err != nil {
		return err
	}
	c.sources.SyncKeys(sources, true)
	return nil
}

// _ is a type assertion
var _ world_control.WatchLoopHandler = (*Controller)(nil).processState

// HandleDirective resolves no directives.
func (c *Controller) HandleDirective(
	ctx context.Context,
	inst directive.Instance,
) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
func (c *Controller) Close() error {
	c.engine.ClearContext()
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
