package block

import (
	"context"
	"errors"
	"strings"
)

// UnavailableError reports a read that no source served while a member of
// the group that may hold the block did not answer, so a later read may find
// it. It matches ErrUnavailable and the failure that kept a member from
// answering. A reader that stopped at the block, such as replay, finds the
// block in Ref with UnavailableRef.
type UnavailableError struct {
	// Ref is the block that was read.
	Ref *BlockRef
	// Unanswered names the members that did not answer, sorted, or is empty
	// when the source cannot tell which members may hold the block.
	Unanswered []string
	// Cause is the first failed request, or nil when the members that did
	// not answer were never asked.
	Cause error
}

// Error names the block, the members that did not answer, and the cause.
func (e *UnavailableError) Error() string {
	// Name the block and the members that did not answer.
	var b strings.Builder
	b.WriteString(ErrUnavailable.Error())
	if e.Ref != nil {
		b.WriteString(" ")
		b.WriteString(e.Ref.MarshalString())
	}
	if len(e.Unanswered) != 0 {
		b.WriteString(": no answer from ")
		b.WriteString(strings.Join(e.Unanswered, ", "))
	}

	// Append the failure that kept a member from answering.
	if e.Cause != nil {
		b.WriteString(": ")
		b.WriteString(e.Cause.Error())
	}
	return b.String()
}

// Unwrap returns ErrUnavailable and the cause, when there is one.
func (e *UnavailableError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrUnavailable}
	}
	return []error{ErrUnavailable, e.Cause}
}

// UnavailableRef returns the block an UnavailableError in err's chain names,
// or nil when err carries none. A reader that stopped at a block it could not
// read waits on that block with a waiting read.
func UnavailableRef(err error) *BlockRef {
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) {
		return nil
	}
	return unavailable.Ref
}

// waitingReadKey is the context key of WithWaitingRead.
type waitingReadKey struct{}

// WithWaitingRead returns ctx under which a read of a block that is
// unavailable, because a member that may hold it did not answer or a source
// has not started, waits for a change, such as a member connecting or the
// group changing, and asks again. It returns once a source serves the block,
// every member answered that it lacks it, or ctx ends. Only background work
// that must have the block, such as a replica copy or an engine catching up
// to another writer's head, reads this way: a foreground read and a World
// write report the block unavailable at once.
func WithWaitingRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, waitingReadKey{}, true)
}

// WithoutWaitingRead returns ctx under which reads report an unavailable
// block at once, for a reader that asks a fallback source before it waits.
func WithoutWaitingRead(ctx context.Context) context.Context {
	if !IsWaitingRead(ctx) {
		return ctx
	}
	return context.WithValue(ctx, waitingReadKey{}, false)
}

// IsWaitingRead reports whether reads under ctx wait for an unavailable block,
// as WithWaitingRead describes.
func IsWaitingRead(ctx context.Context) bool {
	waiting, _ := ctx.Value(waitingReadKey{}).(bool)
	return waiting
}
