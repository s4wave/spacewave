package volume_controller

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/bucket"
	trace "github.com/s4wave/spacewave/db/traceutil"
	volume "github.com/s4wave/spacewave/db/volume"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// maxConstructionAttempts caps consecutive failed volume constructions before
// the failure is treated as permanent. The controllerbus loader restarts a
// controller whose Execute returned an error with exponential backoff and no
// elapsed-time ceiling, so without this cap a wedged environment (for example
// OPFS GetRoot failing with UnknownError) loops forever at the backoff ceiling
// while boot waits silently. After this many consecutive failures, retrying
// has stopped being plausible. The controller records a terminal error and
// stops so GetVolume surfaces it to the boot failure path.
const maxConstructionAttempts = 5

// Controller implements a common volume controller.
//
// The controller manages a volume's lifecycle, including setup, teardown,
// garbage collection, and background tasks. The volume interface is implemented
// by many volume types, which then use the common volume controller.
type Controller struct {
	// le is the root logger.
	le *logrus.Entry
	// config is the volume controller config.
	config *Config
	// bus is the controller bus.
	bus bus.Bus
	// ctor is the constructor.
	ctor volume.Constructor
	// volume contains the controlled volume.
	// The container contains nil if the volume is not ready.
	volume *ccontainer.CContainer[*volumeCtxPair]
	// controllerInfo contains the controller info.
	controllerInfo *controller.Info

	// bucketHandles contains open bucket handles.
	// key: bucket id
	bucketHandles *keyed.KeyedRefCount[string, *bucketHandleTracker]

	// constructionFailures counts consecutive failed volume constructions
	// that the loader must restart. An open that can be waited out is retried
	// on this instance and is not counted.
	constructionFailures int

	// terminalMtx guards the fields below.
	terminalMtx sync.Mutex
	// constructErr is the failure that ended the last construction, or nil.
	constructErr error
	// terminalErr records a permanent (non-retryable) construction failure.
	// Once set, the controller has stopped restarting and GetVolume returns
	// this error instead of waiting for a volume that can never be constructed.
	// Close sets it too: the loader restarts a new controller, never this one.
	terminalErr error
	// terminalDone is closed once terminalErr is set.
	terminalDone chan struct{}
}

// volumeCtxPair is a volume and ctx pair.
type volumeCtxPair struct {
	vol volume.Volume
	ctx context.Context
	// holds delays the close of vol, or is nil when closing vol closes no
	// storage.
	holds *closeHolds
}

// heldStore returns the pair's volume as StoreOps, or nil for a nil pair.
func (p *volumeCtxPair) heldStore() block.StoreOps {
	if p == nil || p.vol == nil {
		return nil
	}
	return p.vol
}

// NewController constructs a new volume controller.
func NewController(
	le *logrus.Entry,
	config *Config,
	bus bus.Bus,
	info *controller.Info,
	ctor volume.Constructor,
) *Controller {
	if config == nil {
		config = &Config{}
	}

	ctrl := &Controller{
		le:             le,
		config:         config,
		bus:            bus,
		controllerInfo: info,
		ctor:           ctor,

		volume:       ccontainer.NewCContainer[*volumeCtxPair](nil),
		terminalDone: make(chan struct{}),
	}
	ctrl.bucketHandles = keyed.NewKeyedRefCount(ctrl.newBucketHandleTracker)
	return ctrl
}

// newBucketHandleTracker builds a bucket resolution routine for the registry.
func (c *Controller) newBucketHandleTracker(bucketID string) (keyed.Routine, *bucketHandleTracker) {
	// Bind only the readiness and restart operations the tracker needs.
	h := &bucketHandleTracker{
		waitVolume: c.waitVolumePair,
		restart: func() {
			_, _ = c.bucketHandles.RestartRoutine(bucketID)
		},
		bucketID:  bucketID,
		handleCtr: ccontainer.NewCContainer[*bucketHandle](nil),
	}

	// Give the registry the routine and the tracker it publishes through.
	return h.execute, h
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	// Keep volume activity within the controller execution lifetime.
	volCtx, volCtxCancel := context.WithCancel(ctx)
	defer volCtxCancel()

	// Construct the volume on this controller, waiting out an open that can clear.
	v, err := c.constructVolume(volCtx)
	if v == nil {
		return err
	}
	defer v.Close()

	// Let the holders finish their work before the volume closes its storage.
	var holds *closeHolds
	if _, delegates := v.(closeDelegator); !delegates {
		holds = newCloseHolds()
		defer holds.drain()
	}

	// Prepare readiness diagnostics and the volume execution error channel.
	le := c.le.WithField("peer-id", v.GetPeerID().String())
	le.Debug("volume constructed, initializing")
	errCh := make(chan error, 1)
	pushErr := func(err error) {
		if err == nil {
			return
		}
		select {
		case errCh <- err:
		default:
		}
	}

	// Join volume execution and GC before closing their shared storage.
	var routines errgroup.Group
	defer func() {
		volCtxCancel()
		_ = routines.Wait()
	}()
	executeVolume := v.Execute
	routines.Go(func() error {
		if err := executeVolume(volCtx); err != nil {
			pushErr(err)
		}
		return nil
	})

	// Register the volume peer with the controller bus.
	if !c.config.GetDisablePeer() {
		peerWithPriv, err := v.GetPeer(ctx, true)
		if err != nil {
			return err
		}

		peerCtrl := peer_controller.NewController(le, peerWithPriv)
		peerCtrlRel, err := c.bus.AddController(ctx, peerCtrl, nil)
		if err != nil {
			le.WithError(err).Warn("failed to mount the peer controller")
		} else {
			defer peerCtrlRel()
		}
	}

	// Publish the ready volume and enable bucket-handle activity.
	le.WithField("volume-id", v.GetID()).Debug("volume ready")
	_, publishTask := trace.NewTask(ctx, "hydra/volume/controller/publish-ready")
	c.volume.SetValue(&volumeCtxPair{
		ctx:   volCtx,
		vol:   v,
		holds: holds,
	})
	publishTask.End()
	c.bucketHandles.SetContext(ctx, true)

	// Report the health of a volume this controller collects while it runs.
	if _, delegates := v.(gcDelegator); !delegates {
		if hw, ok := v.(volume.HealthWatcher); ok {
			defer volume.RegisterHealth(hw)()
		}
	}

	// Run GC within the same joined volume lifetime.
	routines.Go(func() error {
		if err := c.runGCSweep(volCtx); err != nil {
			pushErr(err)
		}
		return nil
	})

	// Start garbage collection and wait for shutdown or execution failure.
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-errCh:
	}

	// Disable bucket-handle activity before returning the terminal error.
	c.bucketHandles.SetContext(nil, false)
	return err
}

// restartBucketHandle resets a bucket handle for a particular bucket id.
//
// If conf is set, the controller attempts to use conf instead of fetching the
// configuration from the volume.
// If updating the handle was successful, the controller returns the updated
// handle.
func (c *Controller) restartBucketHandle(bucketID string, conf *bucket.Config) *bucketHandle {
	if tracker, _ := c.bucketHandles.GetKey(bucketID); tracker != nil {
		return tracker.updateBucketConfig(conf)
	}
	_, _ = c.bucketHandles.RestartRoutine(bucketID)
	return nil
}

// HandleDirective asks if the handler can resolve the directive.
// If the handler can resolve the directive, HandleDirective returns a resolver.
// Otherwise, HandleDirective returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
func (c *Controller) HandleDirective(
	ctx context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	dir := di.GetDirective()
	switch d := dir.(type) {
	case volume.LookupVolume:
		return directive.R(c.resolveLookupVolume(ctx, di, d))
	case block_store.LookupBlockStore:
		return directive.R(c.resolveLookupBlockStore(ctx, di, d))
	case bucket.ApplyBucketConfig:
		return directive.R(c.resolveApplyBucketConf(ctx, di, d))
	case bucket.BuildBucketAPI:
		return directive.R(c.resolveBuildBucketAPI(ctx, di, d))
	case volume.ListBuckets:
		return directive.R(c.resolveListBuckets(ctx, di, d))
	case volume.BuildObjectStoreAPI:
		return directive.R(c.resolveBuildObjectStoreAPI(ctx, di, d))
	}

	return nil, nil
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return c.controllerInfo
}

// GetHeldStore returns the ready volume, or nil before it is ready.
func (c *Controller) GetHeldStore() block.StoreOps {
	return c.volume.GetValue().heldStore()
}

// WaitHeldStore waits until the ready volume differs from prev.
func (c *Controller) WaitHeldStore(ctx context.Context, prev block.StoreOps) (block.StoreOps, error) {
	pair, err := c.volume.WaitValueWithValidator(ctx, func(pair *volumeCtxPair) (bool, error) {
		return pair.heldStore() != prev, nil
	}, nil)
	return pair.heldStore(), err
}

// volumeConstructionWaiter is a transient construction error that clears when Wait returns.
type volumeConstructionWaiter interface {
	error

	// Wait blocks until the failure can be retried, or ctx ends.
	Wait(context.Context) error
}

// constructVolume builds the controlled volume.
//
// An open that fails because this process still holds the database waits for
// that claim to clear and tries again on this controller. GetVolume is already
// waiting on this instance. Returning the error would make the loader publish
// readiness on a replacement controller. A permanent failure, or a transient
// failure that is not waitable and exceeds the retry cap, is recorded for
// GetVolume and returned as a nil error so the loader does not restart.
func (c *Controller) constructVolume(ctx context.Context) (volume.Volume, error) {
	for {
		// Construct once and keep a successful volume.
		_, task := trace.NewTask(ctx, "hydra/volume/controller/construct")
		v, err := c.ctor(ctx, c.le)
		task.End()
		if err == nil {
			c.constructionFailures = 0
			return v, nil
		}

		// Stop when the volume cannot be constructed in this environment.
		if volume.IsPermanent(err) {
			c.le.WithError(err).Error("volume unavailable: permanent storage error, not retrying")
			c.setTerminal(err)
			return nil, nil
		}

		// Retry on this controller when the open failure will clear.
		if waiter, ok := errors.AsType[volumeConstructionWaiter](err); ok {
			c.le.WithError(err).Warn("volume open waits for the conflicting claim to clear")
			if err := waiter.Wait(ctx); err != nil {
				return nil, err
			}
			continue
		}

		// Return a non-waitable transient failure until the retry cap.
		c.constructionFailures++
		if c.constructionFailures >= maxConstructionAttempts {
			err = volume.Permanent(fmt.Errorf(
				"volume construction failed %d times consecutively: %w",
				c.constructionFailures, err,
			))
			c.le.WithError(err).Error("volume unavailable: retry cap exceeded, not restarting")
			c.setTerminal(err)
			return nil, nil
		}

		// Keep the cause for the waiters that Close wakes.
		c.terminalMtx.Lock()
		c.constructErr = err
		c.terminalMtx.Unlock()
		return nil, err
	}
}

// setTerminal records a permanent construction failure and wakes GetVolume
// waiters. The first error wins. Subsequent calls are ignored.
func (c *Controller) setTerminal(err error) {
	// Serialize the permanent volume construction failure.
	c.terminalMtx.Lock()
	defer c.terminalMtx.Unlock()

	// Keep the first terminal error and wake the volume waiters.
	if c.terminalErr != nil {
		return
	}
	c.terminalErr = err
	close(c.terminalDone)
}

// getTerminal returns the recorded permanent construction failure, or nil.
func (c *Controller) getTerminal() error {
	c.terminalMtx.Lock()
	defer c.terminalMtx.Unlock()
	return c.terminalErr
}

// GetVolume returns the controlled volume.
// GetVolume may wait for the volume to be ready. If construction failed
// permanently (for example, the browser denied OPFS storage for this profile),
// GetVolume returns that error instead of waiting for a volume that can never
// be constructed. A controller closed before its volume was ready returns the
// failure that ended it, since the loader starts a new controller in its place.
func (c *Controller) GetVolume(ctx context.Context) (volume.Volume, error) {
	pair, err := c.waitVolumePair(ctx)
	if err != nil {
		return nil, err
	}
	return pair.vol, nil
}

// waitVolumePair is GetVolume, returning the volume with its context and holds.
func (c *Controller) waitVolumePair(ctx context.Context) (*volumeCtxPair, error) {
	// Return the volume immediately when construction has completed.
	if vb := c.volume.GetValue(); vb != nil && vb.vol != nil {
		return vb, nil
	}

	// Report a permanent construction failure before waiting for readiness.
	if err := c.getTerminal(); err != nil {
		return nil, err
	}

	// Race the volume becoming ready against a permanent construction failure.
	errCh := make(chan error, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-stop:
		case <-c.terminalDone:
			select {
			case errCh <- c.getTerminal():
			case <-stop:
			}
		}
	}()

	// Wait for the ready volume or its permanent construction failure. The end
	// of ctx may follow the failure, so report the failure over it.
	pair, err := c.volume.WaitValue(ctx, errCh)
	if err != nil {
		if terr := c.getTerminal(); terr != nil {
			return nil, terr
		}
		return nil, err
	}
	return pair, nil
}

// Close wakes the waiters for a volume that never became ready. The bus closes
// the controller once its execution failed or ended.
func (c *Controller) Close() error {
	// Report the failure that ended the construction, if one did.
	c.terminalMtx.Lock()
	err := c.constructErr
	c.terminalMtx.Unlock()
	if err == nil {
		err = volume.ErrVolumeClosed
	}
	c.setTerminal(fmt.Errorf("volume controller closed before its volume was ready: %w", err))
	return nil
}

// _ is a type assertion
var (
	_ volume.Controller = (*Controller)(nil)
	_ block.StoreHolder = (*Controller)(nil)
)
