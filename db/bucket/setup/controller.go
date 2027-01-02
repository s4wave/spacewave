package bucket_setup

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"

	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "hydra/bucket/setup"

// Controller implements the bucket setup controller.
type Controller struct {
	// le is the log entry.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// conf is the configuration.
	conf *Config
	// mtx guards the fields below.
	mtx sync.Mutex
	// closed indicates close was called.
	closed bool
	// refs releases the directives of the last Execute, on the next Execute or
	// on close.
	refs []func()
}

// NewController constructs a bucket setup controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	conf *Config,
) *Controller {
	return &Controller{
		le:   le,
		bus:  bus,
		conf: conf,
	}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"bucket setup controller",
	)
}

// Execute executes the controller.
func (c *Controller) Execute(ctx context.Context) error {
	// Snapshot configured bucket applications and track the submitted ones.
	// running starts at one so completion waits for the submit loop to end.
	bucketConfs := c.conf.GetApplyBucketConfigs()
	refs := make([]func(), 0, len(bucketConfs)*2)
	var running atomic.Int32
	running.Store(1)

	// Report the first application failure without blocking other buckets.
	errCh := make(chan error, 1)
	handleErr := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	// Build and submit each valid bucket configuration directive.
	for i, conf := range bucketConfs {
		if conf.GetConfig().SizeVT() == 0 {
			continue
		}
		le := c.le.
			WithField("apply-bucket-config-idx", i).
			WithField("apply-bucket-config-id", conf.GetConfig().GetId())
		conf = conf.CloneVT()
		if conf.GetConfig().GetRev() == 0 {
			conf.Config.Rev = 1
		}
		dir, err := conf.BuildDirective()
		if err != nil {
			le.WithError(err).Warn("apply bucket config was invalid")
			continue
		}
		di, ref, err := c.bus.AddDirective(ctx, dir, nil)
		if err != nil {
			le.WithError(err).Warn("apply bucket config failed")
			continue
		}

		// Release each directive when idle and publish completion or failure.
		running.Add(1)
		var markedNotRunning atomic.Bool
		refs = append(refs,
			di.AddIdleCallback(func(isIdle bool, errs []error) {
				for _, err := range errs {
					if err != nil && err != context.Canceled {
						le.WithError(err).Warn("apply bucket config failed")
						handleErr(err)
						return
					}
				}
				if !isIdle || markedNotRunning.Swap(true) {
					return
				}
				if running.Add(-1) == 0 {
					handleErr(nil)
				}
			}),
			ref.Release,
		)
	}

	// Complete once every submitted directive is idle, or now when none was.
	if running.Add(-1) == 0 {
		handleErr(nil)
	}

	// Retain the directives in place of an earlier Execute's, which ended in an
	// error, or release them when the controller already closed.
	if len(refs) != 0 {
		c.le.Infof("applied %d bucket configs", len(refs)/2)
	}
	c.mtx.Lock()
	if !c.closed {
		c.refs, refs = refs, c.refs
	}
	c.mtx.Unlock()
	for _, release := range refs {
		release()
	}

	// Wait for cancellation, the first application error, or completion.
	select {
	case <-ctx.Done():
		return context.Canceled
	case err := <-errCh:
		return err
	}
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(
	ctx context.Context,
	inst directive.Instance,
) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing resources.
func (c *Controller) Close() error {
	// Take the retained directives, and have a running Execute release its own.
	c.mtx.Lock()
	refs := c.refs
	c.closed, c.refs = true, nil
	c.mtx.Unlock()

	// Release them outside the lock.
	for _, release := range refs {
		release()
	}
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
