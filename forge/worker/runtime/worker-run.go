//go:build !tinygo

package forge_worker_runtime

import (
	"context"
	"sync/atomic"

	"github.com/pkg/errors"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	sandbox_reconciler "github.com/s4wave/spacewave/sdk/sandbox/reconciler"
	"github.com/sirupsen/logrus"
)

// workerRun starts and stops the work of one Worker execution as the Device's
// declaration and the hold on its computer change. The Execute goroutine calls
// its methods.
//
// A Worker without a declaration still runs work that needs no declared
// capacity. A held Worker runs nothing.
type workerRun struct {
	// ctx is the lifetime of the Worker execution.
	ctx context.Context
	// le reports runtimes that did not stop.
	le *logrus.Entry
	// r is the Worker.
	r *forgeWorkerResource
	// reconciler runs the kept sandboxes.
	reconciler *sandbox_reconciler.Reconciler
	// exited receives the result of a Worker controller that ended by itself.
	exited chan error
	// admitted is whether admission holds a declaration for this Worker.
	admitted bool
	// stopController ends the running Worker controller, or is nil without one.
	stopController func()
}

// apply brings the Worker to next. Controllers always stop before the runtimes
// they wait for, so an interrupted job stays unsettled and runs again later.
func (w *workerRun) apply(next *workerDeclaration) error {
	// Give no capacity to a held Worker.
	declaration := next.declaration
	if next.held {
		declaration = nil
	}

	// Stop the jobs whose runtimes admission or the hold is about to stop.
	admits := declaration.GetWorkerObjectKey() == w.r.objectKey
	if next.held || (w.admitted && !admits) {
		w.stopJobs()
	}

	// Keep sandboxes from starting before consent ends, since a refused start
	// counts as a failure. The reconciler stops the ones it runs.
	if next.held {
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(w.ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
		err := w.reconciler.Suspend(stopCtx)
		cancelStop()
		if err != nil {
			w.le.WithError(err).Error("sandboxes still run on a held computer; stopping them again")
		}
	}

	// Claim the declared capacity, or withdraw it with the consent.
	if err := w.r.admission.ApplyDeclaration(w.ctx, next.deviceKey, declaration); err != nil {
		if !logHeldStop(w.le, err) {
			return err
		}
	}
	w.admitted = admits

	// Stop whatever sandbox is left, which nothing may start again. A sandbox
	// that used up the time above must not leave these without any.
	if next.held {
		stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(w.ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
		defer cancelStop()
		if err := w.r.sandboxRegistry.StopAll(stopCtx); err != nil {
			w.le.WithError(err).Error("stop remaining sandboxes on a held computer")
		}
		w.le.WithField("hold", next.holdID).Info("computer is held; Worker runs no work")
		return nil
	}

	// Run jobs and kept sandboxes under the new declaration.
	w.reconciler.Resume()
	w.reconciler.NotifyDeclarationChanged()
	return w.startJobs()
}

// startJobs runs a Worker controller unless one runs.
func (w *workerRun) startJobs() error {
	// Report only the first exit that stopJobs did not cause. It ends Execute,
	// and a blocked send would keep the controller from being released.
	if w.stopController != nil {
		return nil
	}
	var stopping atomic.Bool
	conf := worker_controller.NewConfig(w.r.engineID, w.r.objectKey, w.r.peerID, true)
	release, err := w.r.b.AddController(w.ctx, worker_controller.NewController(w.le, w.r.b, conf), func(exitErr error) {
		if stopping.Load() {
			return
		}
		select {
		case w.exited <- exitErr:
		default:
		}
	})
	if err != nil {
		return errors.Wrap(err, "add forge worker controller")
	}

	// Mark the stop as intended before the release reports it.
	w.stopController = func() {
		stopping.Store(true)
		release()
	}
	return nil
}

// stopJobs ends the Worker controller and waits until every Execution controller
// it started is canceled.
func (w *workerRun) stopJobs() {
	// End the controller, which gives up its Executions.
	if w.stopController == nil {
		return
	}
	w.stopController()
	w.stopController = nil

	// A computer must not stay busy because a controller is stuck, so go on
	// after the timeout.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), forge_runtime.DefaultOwnerLeaseDuration/3)
	defer cancel()
	if err := worker_controller.WaitExecutionsCanceled(ctx, w.r.b, w.r.engineID, w.r.objectKey); err != nil {
		w.le.WithError(err).Error("executions did not stop; their jobs may be marked failed")
	}
}
