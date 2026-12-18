package world

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// TestIsOpRefusedError pins which errors are refusals: the typed refusal and a
// plugin or guard rejection, wrapped or not, and nothing else.
func TestIsOpRefusedError(t *testing.T) {
	// Both final verdicts are refusals, bare and wrapped.
	cause := errors.New("cannot apply")
	refusals := []error{
		NewOpRefusedError(cause),
		&OperationRejection{Code: "test/refused", Message: "refused"},
	}
	for _, refusal := range refusals {
		if !IsOpRefusedError(refusal) || !IsOpRefusedError(fmt.Errorf("callback: %w", refusal)) {
			t.Fatalf("%v: want a refusal, bare and wrapped", refusal)
		}
	}

	// A refusal wraps once and keeps its cause.
	refused := NewOpRefusedError(cause)
	if NewOpRefusedError(refused) != refused || !errors.Is(refused, cause) {
		t.Fatal("re-wrapping a refusal must keep it and its cause")
	}
	rejection := &OperationRejection{Message: "refused"}
	if NewOpRefusedError(rejection) != error(rejection) {
		t.Fatal("a rejection is already a refusal")
	}

	// Read failures and cancellations wait: none is a refusal.
	for _, failure := range []error{nil, cause, block.ErrNotFound, context.Canceled, ErrEngineUnguardedOp} {
		if IsOpRefusedError(failure) {
			t.Fatalf("%v: a failure to read is not a refusal", failure)
		}
	}
}

// TestRefuseObjectNotFound pins that only a missing object is refused.
func TestRefuseObjectNotFound(t *testing.T) {
	// A missing object is a refusal that keeps its sentinel.
	err := RefuseObjectNotFound(fmt.Errorf("lookup: %w", ErrObjectNotFound))
	if !IsOpRefusedError(err) || !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("missing object = %v, want a refusal wrapping ErrObjectNotFound", err)
	}

	// Any other error, and nil, pass through unchanged.
	cause := errors.New("storage failed")
	if got := RefuseObjectNotFound(cause); got != cause {
		t.Fatalf("storage failure = %v, want it unchanged", got)
	}
	if got := RefuseObjectNotFound(nil); got != nil {
		t.Fatalf("nil = %v", got)
	}
}
