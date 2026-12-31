package provider_spacewave

import (
	"context"

	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

type bstoreSyncOwner struct {
	le      *logrus.Entry
	sc      *syncController
	execute func(context.Context) error
	jobs    *routine.RoutineContainer
}

func newBstoreSyncOwner(
	le *logrus.Entry,
	sc *syncController,
) *bstoreSyncOwner {
	return newBstoreSyncOwnerWithRoutine(
		le,
		sc,
		sc.Execute,
		routine.WithRetry(providerBackoff),
	)
}

func newBstoreSyncOwnerWithRoutine(
	le *logrus.Entry,
	sc *syncController,
	execute func(context.Context) error,
	opts ...routine.Option,
) *bstoreSyncOwner {
	// Build the owner and its routine container.
	o := &bstoreSyncOwner{
		le:      le,
		sc:      sc,
		execute: execute,
	}
	o.jobs = routine.NewRoutineContainerWithLogger(
		le.WithField("routine", "bstore-sync"),
		opts...,
	)
	o.jobs.SetRoutine(o.run)
	return o
}

// Start runs the sync routine until Stop is called.
func (o *bstoreSyncOwner) Start(ctx context.Context) {
	o.jobs.SetContext(ctx, true)
}

// Stop ends the sync routine and waits for it to return.
func (o *bstoreSyncOwner) Stop() {
	waitCh, _ := o.jobs.SetRoutine(nil)
	o.jobs.ClearContext()
	if waitCh != nil {
		<-waitCh
	}
}

// run executes one sync attempt and records its failure before it returns. The
// container may start the next attempt before it calls an exit callback, so
// recording there could put an old error over the state of a newer attempt.
func (o *bstoreSyncOwner) run(ctx context.Context) error {
	err := o.execute(ctx)
	if ctx.Err() == nil {
		o.recordFailure(err)
	}
	return err
}

// recordFailure logs a failed attempt and records it in the sync telemetry.
func (o *bstoreSyncOwner) recordFailure(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	o.le.WithError(err).Warn("sync controller exited with error; will retry")
	o.sc.recordSyncOwnerError(err)
}
