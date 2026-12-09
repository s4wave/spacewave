package flowgraph_run

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// gateWatcher wakes the run loop whenever one referenced FlowgraphGate changes.
type gateWatcher struct {
	// c is the run controller.
	c *Controller
	// loop watches the FlowgraphGate object.
	loop *world_control.WatchLoop
}

// newGateWatcher constructs the watcher routine for a FlowgraphGate object key.
func (c *Controller) newGateWatcher(key string) (keyed.Routine, *gateWatcher) {
	w := &gateWatcher{c: c}
	w.loop = world_control.NewWatchLoop(
		c.le.WithField("object-loop", "flowgraph-run-gate"),
		key,
		w.processState,
	)
	return w.execute, w
}

// execute watches the FlowgraphGate until the run no longer references it.
func (w *gateWatcher) execute(ctx context.Context) error {
	return w.loop.Execute(ctx, world.NewEngineWorldState(w.c.engine, false))
}

// processState wakes the run loop, which reads the gate inside its advance tx.
func (w *gateWatcher) processState(
	context.Context,
	*logrus.Entry,
	world.WorldState,
	world.ObjectState,
	*bucket.ObjectRef,
	uint64,
) (bool, error) {
	w.c.loop.Wake()
	return true, nil
}

// watchedGateKeys returns the sorted unique FlowgraphGate object keys referenced
// by any Step in runKey (and any active nested composite child runs) while the
// run is neither COMPLETE nor CANCELLED.
func watchedGateKeys(ctx context.Context, ws world.WorldState, runKey string) ([]string, error) {
	// Walk the run and active composite children without duplicating keys.
	seenRuns := make(map[string]bool)
	gateSet := make(map[string]bool)
	if err := collectWatchedGateKeys(ctx, ws, runKey, seenRuns, gateSet); err != nil {
		return nil, err
	}
	if len(gateSet) == 0 {
		return nil, nil
	}
	return slices.Sorted(maps.Keys(gateSet)), nil
}

// collectWatchedGateKeys accumulates FlowgraphGate keys from runKey and active children.
func collectWatchedGateKeys(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	seenRuns map[string]bool,
	gateSet map[string]bool,
) error {
	// Guard against cycles and stop watching once a run is terminal.
	if seenRuns[runKey] {
		return nil
	}
	seenRuns[runKey] = true
	obj, run, graph, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if errors.Is(err, world.ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state := run.GetState()
	if state == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED ||
		state == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
		return nil
	}

	// Collect every Step's gate_object_key from the pinned graph.
	for _, node := range graph.GetNodes() {
		if gateKey := strings.TrimSpace(node.GetStep().GetGateObjectKey()); gateKey != "" {
			gateSet[gateKey] = true
		}
	}
	for _, activation := range run.GetActivations() {
		if activation.GetDone() || activation.GetChildRunKey() == "" {
			continue
		}
		if err := collectWatchedGateKeys(ctx, ws, activation.GetChildRunKey(), seenRuns, gateSet); err != nil {
			return err
		}
	}
	return nil
}

// _ is a type assertion.
var _ world_control.WatchLoopHandler = (*gateWatcher)(nil).processState
