package world

import (
	"context"
	"fmt"
	"os"
)

// maxForkedTries is how many tries of a write a rerunning loop marks with
// WithReruns. The tries after them hold the writer from open, so a write that
// keeps losing to shorter ones finishes. A held writer stops every other write
// for all of its round trips, so one record many writers share costs the whole
// World when this is small.
const maxForkedTries = 8

// RefuseFirstTryEnv set to "on" makes an engine refuse the commit of the first
// try of every write that ExecTransaction or an engine WorldState reruns. It is
// for tests that check a program's callbacks are safe to run again.
const RefuseFirstTryEnv = "SPACEWAVE_WORLD_REFUSE_FIRST_TRY"

// errFirstTryRefused ends a commit RefuseFirstTryEnv refused.
var errFirstTryRefused = fmt.Errorf("%s refused the first try: %w", RefuseFirstTryEnv, ErrSuperseded)

// rerunsKey is the context key of a tryMark.
type rerunsKey struct{}

// tryMark describes the try a write is opened for.
type tryMark struct {
	// reruns is set when the caller runs the write again once superseded.
	reruns bool
	// first is set on the first try of a rerunning loop.
	first bool
}

// WithReruns states whether the caller opening a write with ctx runs the write
// again when it is superseded. An engine may run such a write on a private fork
// that another commit can refuse. It holds the writer for any other write, from
// open to commit, so a caller that never reruns loses to no other write.
// The World's seqno is not checked as a read is: a write that stores it or
// decides by it may commit onto a later one, so do not mark such a write.
// Mark only the ctx that opens the write: a callback's own writes have callers
// of their own.
func WithReruns(ctx context.Context, reruns bool) context.Context {
	return context.WithValue(ctx, rerunsKey{}, tryMark{reruns: reruns})
}

// Reruns reports whether ctx carries WithReruns set to true.
func Reruns(ctx context.Context) bool {
	mark, _ := ctx.Value(rerunsKey{}).(tryMark)
	return mark.reruns
}

// FirstTryRefusal returns the error the commit of a write opened with ctx must
// return under RefuseFirstTryEnv, or nil. The engine that commits the write
// asks, and not the loop, since an engine that lends out part of a larger
// write never refuses that part.
func FirstTryRefusal(ctx context.Context) error {
	if mark, _ := ctx.Value(rerunsKey{}).(tryMark); mark.first && os.Getenv(RefuseFirstTryEnv) == "on" {
		return errFirstTryRefused
	}
	return nil
}

// openTry returns the ctx that opens try number try of a write a loop reruns,
// or ctx itself for a read.
func openTry(ctx context.Context, write bool, try int) context.Context {
	if !write {
		return ctx
	}
	return context.WithValue(ctx, rerunsKey{}, tryMark{reruns: try < maxForkedTries, first: try == 0})
}
