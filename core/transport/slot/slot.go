// Package transport_slot runs at most one transport at a time.
package transport_slot

import (
	"context"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// abandonedStopTimeout bounds stopping a transport for a caller that gave up,
// so a transport that does not close cannot hold the caller for good.
const abandonedStopTimeout = 10 * time.Second

// Transport is what a Slot runs.
type Transport interface {
	comparable
	// Execute runs the transport until ctx ends. An error before the transport
	// is ready retries it.
	Execute(ctx context.Context) error
	// AwaitReady waits until the transport is ready, and returns the error of a
	// transport that cannot become ready.
	AwaitReady(ctx context.Context) error
	// Err returns the failure that ended the transport, or nil.
	Err() error
}

// Slot holds at most one running transport of type T, started with a
// configuration of type C. A replacement starts only after the transport before
// it closed.
//
// Slot.tla models the callers, the transports and the lock.
type Slot[T Transport, C comparable] struct {
	// le is the logger.
	le *logrus.Entry
	// retry paces the startup attempts of a transport.
	retry *backoff.Backoff
	// changed runs after the current transport starts or ends, or is nil.
	changed func()

	// mtx serializes replacing and stopping the transport.
	mtx csync.Mutex
	// bcast fires when the current transport or its phase changes, and guards
	// cur and the fields of each run marked below.
	bcast broadcast.Broadcast
	// cur is the current run, or nil.
	cur *run[T, C]
}

// run is one transport the slot started.
type run[T Transport, C comparable] struct {
	// transport is the transport.
	transport T
	// config is what it was started with.
	config C
	// rc runs the transport, retrying a failed startup.
	rc *routine.RoutineContainer
	// readyRc publishes when the transport becomes ready or fails to.
	readyRc *routine.RoutineContainer
	// phase is the run's position in its lifecycle. Guarded by Slot.bcast.
	phase phase
	// err is why an exited run ended. Guarded by Slot.bcast.
	err error
}

// New builds an empty slot. changed, if set, runs outside the slot's locks
// whenever the current transport starts or ends.
func New[T Transport, C comparable](le *logrus.Entry, retry *backoff.Backoff, changed func()) *Slot[T, C] {
	return &Slot[T, C]{le: le, retry: retry, changed: changed}
}

// Get returns the current transport, which may still be starting, or the zero
// value when none runs.
func (s *Slot[T, C]) Get() T {
	st, _ := s.GetWithWait()
	return st
}

// GetWithWait returns what Get does and a channel closed at the next change.
func (s *Slot[T, C]) GetWithWait() (T, <-chan struct{}) {
	var st T
	var wait <-chan struct{}
	s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		wait = getWaitCh()
		if s.cur.live() {
			st = s.cur.transport
		}
	})
	return st, wait
}

// Ensure returns a ready transport and whether this call started it. It uses
// the running transport when policy allows it, and otherwise replaces it with
// the one build returns, which runs until owner ends or it is stopped.
//
// A transport this call started stops when ctx ends before it is ready.
func (s *Slot[T, C]) Ensure(
	ctx, owner context.Context,
	config C,
	policy Policy,
	build func() (T, error),
) (T, bool, error) {
	for {
		// Follow the running transport or start one.
		var none T
		r, started, err := s.acquire(ctx, owner, config, policy, build)
		if err != nil {
			return none, false, err
		}

		// Wait until it is ready, starting over when it made way for another.
		err = s.await(ctx, r)
		if err == nil {
			return r.transport, started, nil
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		switch {
		case started && !errors.Is(err, ErrSuperseded):
			err = s.abandon(ctx, r, err)
		case !started && errors.Is(err, ErrStopped):
			continue
		}
		if policy == PolicyFollow && errors.Is(err, ErrSuperseded) {
			continue
		}
		return none, started, err
	}
}

// Stop stops the current transport and waits until it closed. A ctx that ended
// still stops it.
func (s *Slot[T, C]) Stop(ctx context.Context) error {
	return s.StopIf(ctx, func(C) bool { return true })
}

// StopIf stops the current transport, as Stop does, if match accepts its
// configuration.
func (s *Slot[T, C]) StopIf(ctx context.Context, match func(C) bool) error {
	return s.stop(ctx, func(r *run[T, C]) bool { return match(r.config) })
}

// acquire returns the run to wait for and whether it started it.
func (s *Slot[T, C]) acquire(
	ctx, owner context.Context,
	config C,
	policy Policy,
	build func() (T, error),
) (*run[T, C], bool, error) {
	// Serialize with other replacements and stops.
	stopCtx, cancel := stopContext(ctx)
	defer cancel()
	unlock, err := s.mtx.Lock(stopCtx)
	if err != nil {
		return nil, false, err
	}
	defer unlock()

	// Use the running transport if the policy allows it.
	cur := s.current()
	if s.usable(cur, config, policy) {
		s.le.Debug("following the running session transport")
		return cur, false, nil
	}

	// Close the transport it replaces first.
	if cur != nil {
		s.le.Debug("replacing the session transport")
		if err := s.retire(stopCtx, cur, phaseReplaced); err != nil {
			return nil, false, errors.Wrap(err, "stop replaced session transport")
		}
	}

	// Start the new one.
	st, err := build()
	if err != nil {
		return nil, false, errors.Wrap(err, "create session transport")
	}
	return s.start(owner, st, config), true, nil
}

// start publishes a run of st as the current one and starts it on owner. The
// caller holds mtx.
func (s *Slot[T, C]) start(owner context.Context, st T, config C) *run[T, C] {
	// Run the transport, and report its readiness beside it.
	r := &run[T, C]{transport: st, config: config}
	r.rc = routine.NewRoutineContainerWithLogger(
		s.le.WithField("routine", "session-transport"),
		routine.WithRetry(s.retry),
		routine.WithExitCb(func(err error) { s.handleExit(r, err) }),
	)
	r.rc.SetRoutine(st.Execute)
	r.readyRc = routine.NewRoutineContainerWithLogger(s.le.WithField("routine", "session-transport-ready"))
	r.readyRc.SetRoutine(func(ctx context.Context) error {
		err := st.AwaitReady(ctx)
		s.finishStart(r, err, ctx.Err() != nil)
		return nil
	})

	// Publish it before it can report anything.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.cur = r
		broadcast()
	})
	r.readyRc.SetContext(owner, false)
	r.rc.SetContext(owner, false)
	s.notify()
	return r
}

// finishStart records whether a starting run became ready. A run whose owner
// ended was stopped; it did not fail.
func (s *Slot[T, C]) finishStart(r *run[T, C], err error, ownerEnded bool) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Leave a run that was retired meanwhile alone.
		if r.phase != phaseStarting {
			return
		}
		switch {
		case err == nil:
			r.phase = phaseReady
		case ownerEnded:
			r.phase = phaseStopped
		default:
			r.phase, r.err = phaseExited, err
		}
		broadcast()
	})
}

// handleExit empties the slot when a ready transport ends on its own. A startup
// attempt that ended is retried, or finishStart records why it cannot be.
func (s *Slot[T, C]) handleExit(r *run[T, C], err error) {
	// Prefer the transport's own failure to the cancellation it caused.
	if failed := r.transport.Err(); failed != nil {
		err = failed
	}

	// Record the exit of a ready run.
	var ended bool
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if ended = r.phase == phaseReady; !ended {
			return
		}
		r.phase, r.err = phaseExited, err
		if s.cur == r {
			s.cur = nil
		}
		broadcast()
	})
	if ended {
		s.notify()
	}
}

// await waits until r is ready, and returns why when it will not be.
func (s *Slot[T, C]) await(ctx context.Context, r *run[T, C]) error {
	for {
		// Read the phase and the channel that announces the next one.
		var p phase
		var err error
		var wait <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			p, err, wait = r.phase, r.err, getWaitCh()
		})
		switch p {
		case phaseReady:
			return nil
		case phaseReplaced:
			return ErrSuperseded
		case phaseStopped:
			return ErrStopped
		case phaseExited:
			return errors.Wrap(err, "session transport failed to start")
		}

		// Wait for the next phase.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// abandon stops a run whose starter gave up on it and returns why it did.
func (s *Slot[T, C]) abandon(ctx context.Context, r *run[T, C], reason error) error {
	// Stop only this run, which another caller may have replaced.
	if err := s.stop(ctx, func(cur *run[T, C]) bool { return cur == r }); err != nil {
		return errors.Wrap(err, "stop session transport that did not start")
	}

	// Report the replacement rather than the failure it caused.
	var replaced bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		replaced = r.phase == phaseReplaced
	})
	if replaced && ctx.Err() == nil {
		return ErrSuperseded
	}
	return reason
}

// stop stops the current run if match accepts it.
func (s *Slot[T, C]) stop(ctx context.Context, match func(*run[T, C]) bool) error {
	// Serialize with replacements.
	stopCtx, cancel := stopContext(ctx)
	defer cancel()
	unlock, err := s.mtx.Lock(stopCtx)
	if err != nil {
		return err
	}
	defer unlock()

	// Stop the run.
	if cur := s.current(); cur != nil && match(cur) {
		return s.retire(stopCtx, cur, phaseStopped)
	}
	return nil
}

// retire ends r, waits until its transport closed, and empties the slot. A
// transport that does not close before ctx ends keeps the slot, so nothing
// starts beside it. The caller holds mtx.
func (s *Slot[T, C]) retire(ctx context.Context, r *run[T, C], p phase) error {
	// Hide the run, so nobody uses it while it closes.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if r.live() {
			r.phase = p
			broadcast()
		}
	})

	// Cancel its routines and wait for the transport to close.
	r.readyRc.ClearContext()
	exited, _ := r.rc.SetRoutine(nil)
	r.rc.ClearContext()
	if exited != nil {
		select {
		case <-exited:
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "wait for session transport to close")
		}
	}

	// Empty the slot.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.cur == r {
			s.cur = nil
			broadcast()
		}
	})
	s.notify()
	return nil
}

// current returns the current run, or nil.
func (s *Slot[T, C]) current() *run[T, C] {
	var cur *run[T, C]
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		cur = s.cur
	})
	return cur
}

// usable reports whether policy lets a caller with config use r.
func (s *Slot[T, C]) usable(r *run[T, C], config C, policy Policy) bool {
	var usable bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		usable = r.live() && (policy == PolicyFollow || policy == PolicyMatch && r.config == config)
	})
	return usable
}

// notify tells the slot's owner that the current transport changed.
func (s *Slot[T, C]) notify() {
	if s.changed != nil {
		s.changed()
	}
}

// live reports whether the run is starting or ready. The caller holds
// Slot.bcast.
func (r *run[T, C]) live() bool {
	return r != nil && (r.phase == phaseStarting || r.phase == phaseReady)
}

// stopContext returns the context to stop a transport on for a caller with ctx.
// Stopping outlives the caller's cancellation, because a transport left running
// keeps its links. It keeps the caller's deadline until that passes, and is
// bounded once the caller gave up.
func stopContext(ctx context.Context) (context.Context, context.CancelFunc) {
	stopCtx := context.WithoutCancel(ctx)
	if ctx.Err() != nil {
		return context.WithTimeout(stopCtx, abandonedStopTimeout)
	}
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(stopCtx, deadline)
	}
	return context.WithCancel(stopCtx)
}
