package kvtx

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"time"
)

// optimisticAttempts bounds the attempts RunOptimisticTransaction opens
// optimistically before it opens one that holds the writer lock throughout.
const optimisticAttempts = 2

// backgroundOptimisticAttempts is how many conflicting attempts
// RunBackgroundTransaction runs before it may hold the writer.
const backgroundOptimisticAttempts = 3

// backgroundHoldMax bounds how long the body of an attempt that holds the
// writer may run: past it the transaction's reads fail, the attempt commits
// nothing, and the next attempt runs optimistically.
const backgroundHoldMax = 50 * time.Millisecond

// backgroundWarmMax is how long the last conflicting attempt's body may take
// for RunBackgroundTransaction to hold the writer for the next one: half of
// backgroundHoldMax, so a body that qualifies has room to finish under the
// bound rather than alternate between a held overrun and an optimistic
// rerun. It sits above the garbage collector's 20 ms slice budget with room
// for the step that crosses the budget, so a warm slice qualifies; a budget
// raised near it would stop the hold from ever being taken.
const backgroundWarmMax = backgroundHoldMax / 2

// errHoldOverrun is the error of a held attempt whose body ran past
// backgroundHoldMax.
var errHoldOverrun = errors.New("held background attempt ran past its bound")

// BackgroundHoldEnv holds the name of the environment variable that selects
// whether RunBackgroundTransaction may hold the writer after repeated
// conflicts: "on", the default when unset, or "off", which keeps every
// attempt optimistic however often it conflicts.
const BackgroundHoldEnv = "SPACEWAVE_BACKGROUND_HOLD"

// backgroundBackoffMax caps the wait RunBackgroundTransaction takes between
// conflicting attempts.
const backgroundBackoffMax = time.Second

// OptimisticEnv holds the name of the environment variable that turns
// optimistic write transactions off: while it is "off",
// RunOptimisticTransaction opens every attempt holding the writer lock
// throughout, as RunTransactionWithRetry does.
const OptimisticEnv = "SPACEWAVE_OPTIMISTIC_TX"

// optimisticContextKey marks the context a write transaction is opened with
// as optimistic.
type optimisticContextKey struct{}

// boundContextKey marks the context a write transaction is opened with as
// bounding the transaction's reads.
type boundContextKey struct{}

// WithBoundReads returns ctx marked so a transaction opened with it fails
// each read once ctx ends, whatever context the read itself carries, as
// RunBackgroundTransaction relies on to stop a held attempt's body. A
// BoundReadsStore honors the mark; other stores ignore it.
func WithBoundReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, boundContextKey{}, true)
}

// BoundReads returns ctx when WithBoundReads marked it, so a transaction
// opened with ctx ends its reads with it, or nil otherwise.
func BoundReads(ctx context.Context) context.Context {
	if bound, _ := ctx.Value(boundContextKey{}).(bool); bound {
		return ctx
	}
	return nil
}

// IsOptimisticContext reports whether a write transaction opened with ctx
// may run optimistically: read a snapshot without the store's writer lock,
// take the lock only at Commit, and fail Commit with ErrConflict when a
// commit after the snapshot changed what it read. Only
// RunOptimisticTransaction marks a context, and only for opening, so a
// transaction the body opens itself is never optimistic. Stores without an
// optimistic mode ignore the mark.
func IsOptimisticContext(ctx context.Context) bool {
	optimistic, _ := ctx.Value(optimisticContextKey{}).(bool)
	return optimistic
}

// RunOptimisticTransaction runs body in a write transaction that a store
// with an optimistic mode opens without its writer lock, so the body's reads,
// cold or not, delay no other writer. Commit takes the lock and validates the
// reads. On ErrConflict the body runs again on a fresh transaction, and after
// optimisticAttempts conflicts it runs holding the lock throughout, so it
// always finishes. Other failures retry as RunTransactionWithRetry does with
// retry.
//
// The body must be safe to replay, as for RunTransaction, and also safe to
// run concurrently with other bodies, since the lock no longer serializes
// them: shared memory it touches needs its own lock.
func RunOptimisticTransaction[T TransactionLifecycle](
	ctx context.Context,
	open func(context.Context) (T, error),
	body func(context.Context, T) error,
	retry RetryPredicate,
) error {
	// Mark the opening context of the first attempts, and count conflicts.
	conflicts := 0
	attempt := func(ctx context.Context) error {
		// Open optimistically until the conflicts run out or the mode is off.
		openCtx := ctx
		if conflicts < optimisticAttempts && os.Getenv(OptimisticEnv) != "off" {
			openCtx = context.WithValue(ctx, optimisticContextKey{}, true)
		}

		// Run the attempt, counting a conflict.
		err := runTransactionAttempt(ctx, openCtx, true, open, body)
		if errors.Is(err, ErrConflict) {
			conflicts++
		}
		return err
	}

	// Retry conflicts and what retry allows.
	return runOperationWithRetry(
		ctx,
		attempt,
		func(err error) bool { return errors.Is(err, ErrConflict) || retry(err) },
		"kvtx optimistic transaction attempt limit exhausted",
	)
}

// RunBackgroundTransaction runs body as RunOptimisticTransaction does, for
// background work such as garbage collection upkeep, which must not hold the
// store's writer while it reads cold pages: it opens optimistically, so its
// reads delay no writer, and after each conflict it waits before the next
// attempt, from no wait after the first, doubling from a millisecond up to
// backgroundBackoffMax, so a busy store delays the background work rather
// than its writers.
//
// A body that conflicts with every commit, as one reading what each write
// writes does under steady writes, would retry without end. So, when bounded
// reports that open's transactions honor WithBoundReads, as a
// BoundReadsStore's do, once backgroundOptimisticAttempts attempts
// conflicted, an attempt whose body took no more than backgroundWarmMax, and
// so read warm pages, timed apart from its open and its commit's wait for the
// writer, is followed by one that holds the writer throughout and cannot
// conflict. It opens its
// transaction with WithBoundReads, under a context that ends
// backgroundHoldMax after its body starts: a body still running then, as one
// that met cold pages after all, fails at its next read of the transaction,
// whatever context the body reads with, so the attempt commits nothing,
// releases the writer, and counts as a conflict. A writer waits behind a
// held attempt for at most backgroundHoldMax, the one read or batch read in
// flight, and the commit. An attempt that ran longer than backgroundWarmMax
// is followed by an optimistic one. On a store whose reads cannot be bounded,
// and while BackgroundHoldEnv is "off", every attempt is optimistic. Other
// failures retry as RunTransactionWithRetry does with retry. While
// OptimisticEnv is "off" it runs as RunTransactionWithRetry does, holding
// the lock throughout.
func RunBackgroundTransaction[T TransactionLifecycle](
	ctx context.Context,
	bounded bool,
	open func(context.Context) (T, error),
	body func(context.Context, T) error,
	retry RetryPredicate,
) error {
	// Hold the lock throughout while the mode is off.
	if os.Getenv(OptimisticEnv) == "off" {
		return RunTransactionWithRetry(ctx, true, open, body, retry)
	}
	hold, err := BackgroundHold()
	if err != nil {
		return err
	}
	hold = hold && bounded

	// Run attempts, optimistic until the conflicts reach the bound behind a
	// warm attempt, waiting between failures.
	optimistic := context.WithValue(ctx, optimisticContextKey{}, true)
	openCtx, attemptBody, release := optimistic, body, func() {}
	var wait time.Duration
	conflicts, failures := 0, 0
	for {
		// Run an attempt, timing its body alone.
		took := time.Duration(math.MaxInt64)
		timed := func(ctx context.Context, tx T) error {
			start := time.Now()
			defer func() { took = time.Since(start) }()
			return attemptBody(ctx, tx)
		}
		err := runTransactionAttempt(ctx, openCtx, true, open, timed)
		release()
		switch {
		case err == nil:
			return nil
		case errors.Is(err, ErrConflict), errors.Is(err, errHoldOverrun):
			conflicts++
		case retry(err) && failures+1 < transactionAttemptLimit:
			failures++
		default:
			return err
		}

		// Hold the writer next once conflicts repeat behind a warm attempt,
		// with the held body capped.
		openCtx, attemptBody, release = optimistic, body, func() {}
		if hold && conflicts >= backgroundOptimisticAttempts && took <= backgroundWarmMax {
			held, cancel := context.WithCancel(ctx)
			openCtx, attemptBody, release = WithBoundReads(held), capHold(body, cancel), cancel
		}

		// Wait out the backoff, ending early when ctx ends.
		if wait != 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		wait = min(max(2*wait, time.Millisecond), backgroundBackoffMax)
	}
}

// capHold returns body run with end, which ends the context the held
// attempt's transaction bounds its reads by, called backgroundHoldMax after
// the body starts. It fails with errHoldOverrun when end was called before
// the body returned, so RunBackgroundTransaction discards the held attempt
// even when the body swallowed the failed read.
func capHold[T any](body func(context.Context, T) error, end context.CancelFunc) func(context.Context, T) error {
	return func(ctx context.Context, tx T) error {
		// Run the body, ending its reads at the bound.
		bound := time.AfterFunc(backgroundHoldMax, end)
		err := body(ctx, tx)

		// Refuse its work when the bound passed first.
		if !bound.Stop() {
			return errHoldOverrun
		}
		return err
	}
}

// BackgroundHold reads BackgroundHoldEnv: whether RunBackgroundTransaction
// may hold the writer after repeated conflicts. It rejects a value other than
// its two names, so a mistyped switch fails instead of selecting either.
func BackgroundHold() (bool, error) {
	switch v := os.Getenv(BackgroundHoldEnv); v {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, errors.New(BackgroundHoldEnv + " is " + strconv.Quote(v) + ", want on or off")
	}
}
