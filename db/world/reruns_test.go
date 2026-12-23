package world

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// rerunEngine is an Engine whose writes are superseded while losses remain. It
// records whether each write said it reruns.
type rerunEngine struct {
	Engine
	// losses is how many more commits are superseded.
	losses int
	// reruns holds the mark of each write opened.
	reruns []bool
}

// NewTransaction opens a write that records its mark.
func (e *rerunEngine) NewTransaction(ctx context.Context, _ bool) (Tx, error) {
	e.reruns = append(e.reruns, Reruns(ctx))
	return &rerunTx{e: e, refusal: FirstTryRefusal(ctx)}, nil
}

// rerunTx is a write of a rerunEngine.
type rerunTx struct {
	Tx
	// e counts the losses.
	e *rerunEngine
	// refusal is the write's FirstTryRefusal.
	refusal error
}

// Commit loses while losses remain.
func (t *rerunTx) Commit(context.Context) error {
	if t.refusal != nil {
		return t.refusal
	}
	if t.e.losses == 0 {
		return nil
	}
	t.e.losses--
	return ErrSuperseded
}

// Discard does nothing.
func (t *rerunTx) Discard() {}

// TestExecTransactionReruns checks that a rerunning loop marks its first tries
// and then holds the writer, that a callback's own writes carry no mark, and
// that RefuseFirstTryEnv refuses exactly the first try.
func TestExecTransactionReruns(t *testing.T) {
	// Lose every marked try.
	eng := &rerunEngine{losses: maxForkedTries}
	if err := ExecTransaction(t.Context(), eng, true, func(ctx context.Context, _ WorldState) error {
		if Reruns(ctx) {
			return errors.New("the callback's ctx carries the mark")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := append(slices.Repeat([]bool{true}, maxForkedTries), false)
	if !slices.Equal(eng.reruns, want) {
		t.Fatalf("marks %v, want %v", eng.reruns, want)
	}

	// A single attempt passes on only its caller's mark.
	for _, reruns := range []bool{false, true} {
		eng = &rerunEngine{}
		if err := ExecTransactionOnce(WithReruns(t.Context(), reruns), eng, true, func(ctx context.Context, _ WorldState) error {
			if Reruns(ctx) {
				return errors.New("the callback's ctx carries the mark")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(eng.reruns, []bool{reruns}) {
			t.Fatalf("one attempt marked %v, want %v", eng.reruns, reruns)
		}
	}

	// Refuse the first try after its callback ran.
	t.Setenv(RefuseFirstTryEnv, "on")
	eng = &rerunEngine{}
	calls := 0
	if err := ExecTransaction(t.Context(), eng, true, func(context.Context, WorldState) error {
		calls++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(eng.reruns) != 2 {
		t.Fatalf("%d calls in %d writes, want 2 in 2", calls, len(eng.reruns))
	}
}
