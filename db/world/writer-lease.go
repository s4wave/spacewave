package world

import (
	"context"
	"fmt"
	"os"
	"time"
)

// WriterLeaseEnv names the bound on how long a leased World write may hold
// the engine's writer before its Commit begins. It accepts a positive Go
// duration, or "off" for the unbounded hold. An unset or invalid setting uses
// DefaultWriterLease.
const WriterLeaseEnv = "SPACEWAVE_WORLD_WRITER_LEASE"

// DefaultWriterLease is the writer lease when no valid override is set. It
// matches the durability budget a commit spends after it leaves the writer.
const DefaultWriterLease = 30 * time.Second

// ErrWriterLeaseExpired is returned by a leased write the engine discarded
// because it held the writer past its lease before Commit began. Nothing it
// wrote was proposed, so it is a supersession: the writer runs its change
// again in a fresh transaction.
var ErrWriterLeaseExpired = fmt.Errorf("world write held the writer past its lease: %w", ErrSuperseded)

// writerLeaseKey is the context key marking a write as leased.
type writerLeaseKey struct{}

// WithWriterLease marks a write opened with ctx as leased. A write a process
// opens on another's behalf, such as one a remote client drives over RPC
// round trips, holds the writer while its client computes, stalls or loses
// its link, so its host bounds the hold instead of letting one client keep
// every other writer waiting. A Commit that begins within the lease runs to
// its end.
func WithWriterLease(ctx context.Context) context.Context {
	return context.WithValue(ctx, writerLeaseKey{}, struct{}{})
}

// WriterLease returns the lease of a write opened with ctx, or zero for an
// unleased write or a lease WriterLeaseEnv turns off.
func WriterLease(ctx context.Context) time.Duration {
	// An unmarked write is unleased.
	if ctx.Value(writerLeaseKey{}) == nil {
		return 0
	}

	// Read the lease from the environment, or use the default.
	value := os.Getenv(WriterLeaseEnv)
	if value == "off" {
		return 0
	}
	if lease, err := time.ParseDuration(value); err == nil && lease > 0 {
		return lease
	}
	return DefaultWriterLease
}

// maxForkedTries is how many times ExecTransaction lets other writes refuse a
// write before it holds the writer from open. A held writer stops every other
// write for all of its round trips, so one record that many writers share costs
// the whole World when this is small.
const maxForkedTries = 8

// heldWriterKey is the context key of WithHeldWriter.
type heldWriterKey struct{}

// WithHeldWriter makes a write opened with ctx hold the writer from open to
// commit where the engine would run it on a fork. A write that keeps losing to
// shorter ones then finishes in one more run.
func WithHeldWriter(ctx context.Context) context.Context {
	return context.WithValue(ctx, heldWriterKey{}, struct{}{})
}

// HeldWriter reports whether ctx carries WithHeldWriter.
func HeldWriter(ctx context.Context) bool { return ctx.Value(heldWriterKey{}) != nil }
