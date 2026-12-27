package execution_controller

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	"github.com/sirupsen/logrus"
)

// Lease renews one granted claim and cancels its operation ClaimClockSkew before
// the last committed expiry by the wall clock, even if the system slept through it.
// Renewal and settlement stop permanently on a stale epoch. Reclaim cannot overlap
// operation when the reclaimer's clock lead plus operation's cancellation drain
// time stays within ClaimClockSkew.
type Lease struct {
	// le reports transient renewal failures.
	le *logrus.Entry
	// expiry is the initial committed lease deadline.
	expiry time.Time
	// duration is the extension each renewal requests.
	duration time.Duration
	// renew commits a new expiry under the granted claim and honors cancellation.
	renew func(context.Context, time.Time) error
	// nextRenewal returns the renewal time that follows now, at most duration/3
	// later.
	nextRenewal func(now time.Time) time.Time
	// deadline is when the last committed lease fences the operation.
	deadline atomic.Pointer[time.Time]
}

// NewLease constructs a lease for one granted claim with duration greater than
// ClaimClockSkew. renew must honor cancellation and report success only after the
// new expiry commits. Construction and Execute require an already granted claim.
// The lease renews every duration/3.
func NewLease(le *logrus.Entry, expiry time.Time, duration time.Duration, renew func(context.Context, time.Time) error) *Lease {
	return newCadenceLease(le, expiry, duration, renew, func(now time.Time) time.Time { return now.Add(duration / 3) })
}

// newCadenceLease constructs a lease as NewLease does that renews at the times
// nextRenewal returns, each at most duration/3 after now.
func newCadenceLease(
	le *logrus.Entry,
	expiry time.Time,
	duration time.Duration,
	renew func(context.Context, time.Time) error,
	nextRenewal func(now time.Time) time.Time,
) *Lease {
	return &Lease{le: le, expiry: expiry, duration: duration, renew: renew, nextRenewal: nextRenewal}
}

// Execute runs and drains operation under the committed lease. A failed or
// blocked renewal cannot delay cancellation past expiry minus ClaimClockSkew.
// Losing the lease returns nil so a routine does not restart the same claim.
// Execute joins renewal before returning. renew must honor its context.
func (l *Lease) Execute(rctx context.Context, operation func(context.Context) error) error {
	// Fence execution before the published expiry, including on reconstruction.
	l.commitExpiry(l.expiry)
	if l.fenced() {
		return nil
	}
	ctx, cancel := context.WithCancel(rctx)
	defer cancel()

	// Keep the fence and renewal scoped to the operation and join both during
	// shutdown. They wait separately, so a blocked renewal cannot hold the fence.
	keepCtx, stopKeep := context.WithCancel(ctx)
	var keepers sync.WaitGroup
	keepers.Go(func() { l.fenceAtDeadline(keepCtx, cancel) })
	keepers.Go(func() { l.renewUntilCanceled(keepCtx, cancel) })
	defer func() {
		stopKeep()
		keepers.Wait()
	}()

	// Report ordinary operation failures while making lease loss terminal.
	err := operation(ctx)
	if rctx.Err() != nil {
		return context.Canceled
	}
	if ctx.Err() != nil || execution_tx.IsClaimFenced(err) {
		return nil
	}
	return err
}

// commitExpiry moves the fence to ClaimClockSkew before a committed expiry. It
// drops the monotonic reading so that time the system slept counts.
func (l *Lease) commitExpiry(expiry time.Time) {
	deadline := expiry.Add(-forge_execution.ClaimClockSkew).Round(0)
	l.deadline.Store(&deadline)
}

// fenced reports whether the last committed lease reached its fence.
func (l *Lease) fenced() bool {
	return untilWallClock(*l.deadline.Load()) <= 0
}

// fenceAtDeadline cancels the operation when the last committed lease reaches its
// fence. It waits again when a renewal moved the fence during the wait.
func (l *Lease) fenceAtDeadline(ctx context.Context, cancel context.CancelFunc) {
	for waitDeadline(ctx, *l.deadline.Load()) {
		if l.fenced() {
			cancel()
			return
		}
	}
}

// renewUntilCanceled moves the fence only after a committed extension. A lease
// that reached its fence is not renewed, since a peer may be reclaiming it.
func (l *Lease) renewUntilCanceled(ctx context.Context, cancel context.CancelFunc) {
	// Renew a third into the committed lease, or earlier on the lease's cadence.
	next := l.expiry.Add(-l.duration * 2 / 3)
	if first := l.nextRenewal(time.Now()); first.Before(next) {
		next = first
	}

	// Renew until the operation ends or the lease is lost.
	for waitDeadline(ctx, next) {
		// Give up a lease that lapsed before this extension, as after a sleep.
		if l.fenced() {
			cancel()
			return
		}

		// Publish the new expiry before extending local execution authority.
		expiry := time.Now().Add(l.duration)
		err := l.renew(ctx, expiry)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			l.commitExpiry(expiry)
		case execution_tx.IsClaimFenced(err):
			cancel()
			return
		default:
			l.le.WithError(err).Warn("renew execution claim lease")
		}

		// Request the next extension while the committed fence remains armed.
		next = l.nextRenewal(time.Now())
	}
}
