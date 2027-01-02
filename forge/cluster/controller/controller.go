package cluster_controller

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/keyed"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "forge/cluster"

// Controller implements the Cluster controller.
type Controller struct {
	// le is the root logger.
	le *logrus.Entry
	// bus is the execution controller bus.
	bus bus.Bus
	// conf is the config.
	conf *Config
	// objKey is the object key (from the config).
	objKey string
	// peerID is the parsed peer id.
	peerID peer.ID
	// peerIDStr is the peer id string.
	peerIDStr string

	// objLoop is the object tracking loop.
	objLoop *world_control.WatchLoop
	// jobTrackers manages the list of job tracker routines.
	jobTrackers *keyed.Keyed[string, *jobTracker]
	// pruneCh coalesces event-driven background completed-Job prune triggers.
	pruneCh chan struct{}
	// completedSincePrune counts completed Jobs for event-driven prune triggers.
	completedSincePrune atomic.Uint64
}

// NewController constructs a new controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	conf *Config,
) *Controller {
	// Parse the configured peer identity before assembling controller state.
	peerID, _ := conf.ParsePeerID()
	c := &Controller{
		le:        le,
		bus:       bus,
		conf:      conf,
		objKey:    conf.GetObjectKey(),
		peerID:    peerID,
		peerIDStr: peerID.String(),
		pruneCh:   make(chan struct{}, 1),
	}
	c.objLoop = world_control.NewWatchLoop(
		le.WithField("object-loop", "cluster-controller"),
		c.objKey,
		c.ProcessState,
	)
	c.jobTrackers = keyed.NewKeyedWithLogger(
		c.newJobTracker,
		le,
		keyed.WithRetry[string, *jobTracker](&backoff.Backoff{}),
	)
	return c
}

// StartControllerWithConfig starts a controller with a config.
// Waits for the controller to start.
// Returns a Release function to close the controller when done.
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
	return controller.NewInfo(
		ControllerID,
		Version,
		"cluster controller",
	)
}

// Execute executes the controller.
func (c *Controller) Execute(rctx context.Context) error {
	// Bind the job trackers and background tasks to this run's context.
	// Defer bgWg.Wait before ctxCancel so cancellation wakes the background
	// goroutine before Execute waits for it to exit.
	var bgWg sync.WaitGroup
	defer bgWg.Wait()
	ctx, ctxCancel := context.WithCancel(rctx)
	defer ctxCancel()
	c.jobTrackers.SetContext(ctx, true)

	// Activate Jobs with work that predate the active link off the startup path,
	// then run opt-in completed-Job pruning on startup and completion strides.
	engine := world.NewBusEngine(ctx, c.bus, c.conf.GetEngineId())
	bgWg.Go(func() {
		c.backfillActiveJobs(ctx, engine)
		c.runJobPruneLoop(ctx, engine)
	})

	// Sync job trackers to the Cluster's active links.
	return world_control.ExecuteBusWatchLoop(ctx, c.bus, c.conf.GetEngineId(), true, c.objLoop)
}

// ProcessState implements the state reconciliation loop.
func (c *Controller) ProcessState(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	obj world.ObjectState, // may be nil if not found
	rootRef *bucket.ObjectRef, rev uint64,
) (waitForChanges bool, err error) {
	// Wait for the configured cluster object before reconciling its state.
	objKey := c.objKey
	if obj == nil {
		le.Debug("object does not exist, waiting")
		return true, nil
	}

	// check the <type> of the cluster objects
	err = forge_cluster.CheckClusterType(ctx, ws, objKey)
	if err != nil {
		return false, err
	}

	// unmarshal Cluster state
	var clusterState *forge_cluster.Cluster
	_, err = world.AccessObject(ctx, ws.AccessWorldState, rootRef, func(bcs *block.Cursor) error {
		var berr error
		clusterState, berr = forge_cluster.UnmarshalCluster(ctx, bcs)
		if berr == nil {
			berr = clusterState.Validate()
		}
		return berr
	})
	if err != nil {
		return true, err
	}

	// Track only the Jobs that may have work. Idle Jobs stay linked to the
	// Cluster but cost no tracker until a write activates them again.
	jobKeys, err := forge_cluster.ListClusterActiveJobs(ctx, ws, objKey)
	if err != nil {
		return true, err
	}
	c.jobTrackers.SyncKeys(jobKeys, true)
	return true, nil
}

// _ is a type assertion
var _ world_control.WatchLoopHandler = (*Controller)(nil).ProcessState

// HandleDirective asks if the handler can resolve the directive.
// If it can, it returns a resolver. If not, returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
// The passed context is canceled when the directive instance expires.
func (c *Controller) HandleDirective(
	ctx context.Context,
	inst directive.Instance,
) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
