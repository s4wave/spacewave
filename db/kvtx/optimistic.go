package kvtx

import (
	"context"
	"errors"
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

// backgroundHoldMax bounds how long the last conflicting attempt may take for
// RunBackgroundTransaction to run the next one holding the writer, which
// bounds that hold: the next attempt reads the pages it loaded.
const backgroundHoldMax = 50 * time.Millisecond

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
// writes does under steady writes, would retry without end. So once
// backgroundOptimisticAttempts attempts conflicted, an attempt that took no
// more than backgroundHoldMax, and so read warm pages, is followed by one
// that holds the writer throughout and cannot conflict. It holds the writer
// about as long as that warm attempt took, and an attempt that ran longer is
// followed by another optimistic one. BackgroundHoldEnv "off" keeps every
// attempt optimistic. Other failures retry as RunTransactionWithRetry does
// with retry. While OptimisticEnv is "off" it runs as RunTransactionWithRetry
// does, holding the lock throughout.
func RunBackgroundTransaction[T TransactionLifecycle](
	ctx context.Context,
	open func(context.Context) (T, error),
	body func(context.Context, T) error,
	retry RetryPredicate,
) error {
	// Hold the lock throughout while the mode is off.
	if os.Getenv(OptimisticEnv) == "off" {
		return RunTransactionWithRetry(ctx, true, open, body, retry)
	}
	hold, err := backgroundHold()
	if err != nil {
		return err
	}

	// Run attempts, optimistic until the conflicts reach the bound behind a
	// warm attempt, waiting between failures.
	optimistic := context.WithValue(ctx, optimisticContextKey{}, true)
	openCtx := optimistic
	var wait time.Duration
	conflicts, failures := 0, 0
	for {
		start := time.Now()
		err := runTransactionAttempt(ctx, openCtx, true, open, body)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, ErrConflict):
			conflicts++
		case retry(err) && failures+1 < transactionAttemptLimit:
			failures++
		default:
			return err
		}

		// Hold the writer next once conflicts repeat behind a warm attempt.
		openCtx = optimistic
		if hold && conflicts >= backgroundOptimisticAttempts && time.Since(start) <= backgroundHoldMax {
			openCtx = ctx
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

// backgroundHold reads BackgroundHoldEnv: whether RunBackgroundTransaction
// may hold the writer after repeated conflicts. It rejects a value other than
// its two names, so a mistyped switch fails instead of selecting either.
func backgroundHold() (bool, error) {
	switch v := os.Getenv(BackgroundHoldEnv); v {
	case "", "on":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, errors.New(BackgroundHoldEnv + " is " + strconv.Quote(v) + ", want on or off")
	}
}
