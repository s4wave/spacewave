package world

import (
	"context"
	"fmt"
)

// ErrCommitWaitEnded is returned by the commit of a forked write whose
// CommitWait ended before it took the writer. The commit wrote nothing.
var ErrCommitWaitEnded = fmt.Errorf("the caller stopped waiting for the writer: %w", ErrSuperseded)

// commitWaitKey is the context key of WithCommitWait.
type commitWaitKey struct{}

// commitWait is the context value of WithCommitWait. It wraps the context in a
// struct because GoScript cannot assert a value to context.Context.
type commitWait struct {
	// ctx ends the wait.
	ctx context.Context
}

// WithCommitWait makes a commit called with ctx wait for the writer only until
// wait ends. A forked write (WithReruns) takes the writer in its commit, and
// other writes held it from open. Unlike ctx, wait does not touch a commit that
// has the writer, so a caller that must learn whether its write landed passes
// its deadline here and keeps it off ctx. Pass the result to one Commit: a loop
// such as ExecTransaction reads only ctx and would run the write again.
func WithCommitWait(ctx, wait context.Context) context.Context {
	return context.WithValue(ctx, commitWaitKey{}, commitWait{ctx: wait})
}

// CommitWait returns the context WithCommitWait set, or ctx itself.
func CommitWait(ctx context.Context) context.Context {
	if wait, ok := ctx.Value(commitWaitKey{}).(commitWait); ok {
		return wait.ctx
	}
	return ctx
}
