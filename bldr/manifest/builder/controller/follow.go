//go:build !js

package bldr_manifest_builder_controller

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
)

// FollowBuilder runs the builder controller for conf and calls onResult with
// each build it finishes, built or failed, in order, until ctx ends or
// onResult returns an error, which FollowBuilder returns.
//
// A build that a newer change cancels publishes nothing: the builder replaces
// its result promise and FollowBuilder waits on the new one. When the Execute of
// a watching controller fails, such as after a first build that named no input
// to watch, the loader replaces the instance after a delay, and FollowBuilder
// follows the replacement, calling onStart with each instance before its first
// result. A failure to run a watching controller at all is a failed build too.
// A controller that does not watch returns its error.
func FollowBuilder(
	ctx context.Context,
	b bus.Bus,
	conf *Config,
	onStart func(*Controller),
	onResult func(*bldr_manifest_builder.BuilderResult, error) error,
) error {
	for retry := false; ; retry = conf.GetWatch() {
		// Follow one instance until the loader disposes of it.
		err := followBuilderInstance(ctx, b, conf, retry, onStart, onResult)
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil {
			return err
		}
	}
}

// followBuilderInstance follows one builder controller instance. It returns nil
// when the loader disposes of the instance while ctx is live. With retry, it
// waits out the delay of the loader after a failure.
func followBuilderInstance(
	ctx context.Context,
	b bus.Bus,
	conf *Config,
	retry bool,
	onStart func(*Controller),
	onResult func(*bldr_manifest_builder.BuilderResult, error) error,
) error {
	// Wait for a running instance, ending instCtx when it is disposed.
	instCtx, instCancel := context.WithCancel(ctx)
	defer instCancel()
	waitRunning := loader.WaitExecControllerRunningTyped[*Controller]
	if retry {
		waitRunning = loader.WaitExecControllerRunningRetryTyped[*Controller]
	}
	ctrl, _, ctrlRef, err := waitRunning(
		instCtx,
		b,
		resolver.NewLoadControllerWithConfig(conf),
		instCancel,
	)
	if err != nil {
		if instCtx.Err() != nil {
			return nil
		}

		// The loader may be waiting to replace an instance that another
		// follower saw fail.
		if conf.GetWatch() && !retry {
			return onResult(nil, err)
		}
		return err
	}
	defer ctrlRef.Release()
	if onStart != nil {
		onStart(ctrl)
	}

	// Await each result promise, moving to its replacement when a newer
	// change cancels the build before it resolves.
	results := ctrl.GetResultPromise()
	for {
		prom, changed := results.GetPromise()
		if prom != nil {
			result, err := prom.AwaitWithCancelCh(instCtx, changed)
			select {
			case <-changed:
				// Replaced before or as it resolved: the newer build decides.
				continue
			default:
			}
			if instCtx.Err() != nil {
				// An instance finishes its build before it ends, so a promise
				// it kept returns at once.
				lastCtx, lastCancel := context.WithTimeout(ctx, time.Second)
				result, err = prom.Await(lastCtx)
				abandoned := lastCtx.Err() != nil
				lastCancel()
				if abandoned {
					return nil
				}
			}
			if err := onResult(result, err); err != nil {
				return err
			}
		}

		// Wait for the next build's promise.
		select {
		case <-instCtx.Done():
			select {
			case <-changed:
				continue
			default:
				return nil
			}
		case <-changed:
		}
	}
}
