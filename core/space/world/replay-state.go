package space_world

import (
	"context"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
)

// newReplayOpening returns the replay state before the driver's first step.
func newReplayOpening() *sobject.SOReplayState {
	return &sobject.SOReplayState{State: &sobject.SOReplayState_Opening{Opening: &sobject.SOReplayOpening{}}}
}

// ObserveReplay takes the replay state the driver reached, waking serve, the
// writes waiting while replay opens, and any watcher on a change. A wait for a
// handler lasts only while the state waits for one: on any other state it ends.
// The driver calls ObserveReplay on its goroutine, which owns the handler wait.
func (a *Adapter) ObserveReplay(state *sobject.SOReplayState) {
	// Record the state and wake its watchers.
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if a.replayState.EqualVT(state) {
			return
		}
		a.replayState = state
		broadcast()
	})

	// End a handler wait the state left, and report the first catch up.
	switch state.GetWaiting().GetState().(type) {
	case *sobject.SOReplayWait_Handler, *sobject.SOReplayWait_Approval:
	default:
		a.endHandlerWait()
	}
	if state.GetCaughtUp() == nil {
		return
	}
	a.replay.noteCaughtUp()

	// Move the World to the block key of a new key epoch before a writer asks.
	if _, err := a.startBlockKeySwitch(true); err != nil {
		a.le.WithError(err).Warn("cannot start the block key switch")
	}
}

// gateWrite runs admit, which may be nil, under the hold of bcast that finds
// replay caught up. While replay opens it waits for the state to move, until
// ctx ends. In any wait it returns a *sobject.WriteWait, which carries that
// wait and whose Wake closes on the next change of the Adapter's state, without
// running admit.
//
// Invariant: a write is admitted only on a World that applied every operation
// ordered before it that this device has seen. While replay opens or waits at
// any position, the Space takes no write on this device. A turn builds on the
// installed head, which lacks the operation replay waits at and every one after
// it, and a recorded write applied after them would replace what they wrote,
// such as an object root, with nothing to detect the replacement. Opening holds
// the write rather than refuse it, as replay of what this device already holds
// usually reaches the end of its order in moments.
//
// Reloading is terminal: once a write's outcome went unknown, or the mount
// refused a write because it will reload, every write returns
// world.ErrEngineRetired, so its writer runs again on the next adapter after
// it settles the unknown write (WaitSettled), instead of ending as a second
// unknown on a mount that cannot commit. The write waits to return it until
// this adapter's engine stops serving and no lookup publishes it any more,
// which the lookup marks by releasing its AcquireEngine hold, or until ctx
// ends. The mount restarts only after a backoff of up to seconds, and a
// writer that resolved the engine again before then would resolve this one,
// and use up its retries on it. So a write made under an AcquireEngine hold
// of its own waits until ctx ends (see AcquireEngine).
func (a *Adapter) gateWrite(ctx context.Context, admit func() error) error {
	for {
		var held, retired bool
		var err error
		var wait *sobject.WriteWait
		var waitCh <-chan struct{}
		a.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			switch {
			case a.reloading && ((a.engine == nil && a.holders == 0) || a.stopped):
				retired = true
			case a.reloading:
				held, waitCh = true, getWaitCh()
			case a.replayState.GetCaughtUp() != nil:
				if admit != nil {
					err = admit()
				}
			case a.replayState.GetOpening() != nil:
				held, waitCh = true, getWaitCh()
			default:
				wait = &sobject.WriteWait{Wait: a.replayState.GetWaiting().CloneVT(), Wake: getWaitCh()}
			}
		})
		if retired {
			return world.ErrEngineRetired
		}
		if wait != nil {
			return wait
		}
		if !held {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// _ is a type assertion
var _ sobject.ReplayObserver = (*Adapter)(nil)
