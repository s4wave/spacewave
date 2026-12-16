package world_control_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// changesRun is one handler run of a WatchLoop built with changes.
type changesRun struct {
	// changes are the changes the loop passed to the handler.
	changes *world.ChangeSet
}

// changesHarness runs a WatchLoopChangesHandler and reports each run.
type changesHarness struct {
	// runs receives each handler run.
	runs chan changesRun
	// hold, when set, blocks the handler of the run that takes it until it
	// is closed.
	hold chan chan struct{}
	// fail, when set, makes the handler of the run that takes it return an
	// error.
	fail chan struct{}
	// loop is the watch loop under test.
	loop *world_control.WatchLoop
}

// testPred is the predicate the harness handler reads.
var testPred = quad.IRI("test:changes-pred").String()

// newChangesHarness builds a loop whose handler reads the quads with testPred,
// so the loop wakes for changes to them.
func newChangesHarness(le *logrus.Entry) *changesHarness {
	h := &changesHarness{
		runs: make(chan changesRun, 16),
		hold: make(chan chan struct{}, 1),
		fail: make(chan struct{}, 1),
	}
	h.loop = world_control.NewWatchLoopWithChanges(
		le,
		"",
		func(
			ctx context.Context,
			_ *logrus.Entry,
			ws world.WorldState,
			_ world.ObjectState,
			_ *bucket.ObjectRef,
			_ uint64,
			changes *world.ChangeSet,
		) (bool, error) {
			// Read the pattern the test writes, so its changes wake the loop.
			if _, err := ws.LookupGraphQuads(ctx, world.NewGraphQuadWithKeys("", testPred, "", ""), 0); err != nil {
				return false, err
			}
			h.runs <- changesRun{changes: changes}

			// Hold or fail this run when the test asks.
			select {
			case release := <-h.hold:
				select {
				case <-release:
				case <-ctx.Done():
					return false, ctx.Err()
				}
			default:
			}
			select {
			case <-h.fail:
				return true, errors.New("handler failed")
			default:
			}
			return true, nil
		},
	)
	return h
}

// start executes the loop against ws until the test ends.
func (h *changesHarness) start(t *testing.T, ctx context.Context, ws world.WorldState) <-chan error {
	t.Helper()

	// Run the loop on its own goroutine and report how it ended.
	done := make(chan error, 1)
	go func() { done <- h.loop.Execute(ctx, ws) }()
	return done
}

// next waits for the next handler run.
func (h *changesHarness) next(t *testing.T) changesRun {
	t.Helper()
	select {
	case run := <-h.runs:
		return run
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a handler run")
		return changesRun{}
	}
}

// expectIdle verifies the handler does not run for a while.
func (h *changesHarness) expectIdle(t *testing.T) {
	t.Helper()
	select {
	case <-h.runs:
		t.Fatal("handler ran with no change")
	case <-time.After(100 * time.Millisecond):
	}
}

// setQuad writes a quad with testPred.
func setQuad(t *testing.T, ctx context.Context, ws world.WorldState, subject, obj string) world.GraphQuad {
	t.Helper()

	// A quad links existing objects, so create any that are missing.
	for _, key := range []string{subject, obj} {
		found, err := ws.HasObject(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if found {
			continue
		}
		o, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(o)
		if err != nil {
			t.Fatal(err)
		}
	}

	// Write the quad in its own commit.
	q := world.NewGraphQuadWithKeys(subject, testPred, obj, "")
	if err := ws.SetGraphQuad(ctx, q); err != nil {
		t.Fatal(err)
	}
	return q
}

// hasQuad reports whether changes lists q.
func hasQuad(changes *world.ChangeSet, q world.GraphQuad) bool {
	return slices.ContainsFunc(changes.Quads, func(c world.GraphQuad) bool {
		return c.GetSubject() == q.GetSubject() && c.GetPredicate() == q.GetPredicate() && c.GetObj() == q.GetObj()
	})
}

// TestWatchLoopChangesSingleAndBatched verifies the loop gives its handler the
// changes after its previous run, for one commit and for several that landed
// while the handler ran.
func TestWatchLoopChangesSingleAndBatched(t *testing.T) {
	// Open the World testbed and start the loop.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	h := newChangesHarness(tb.Logger)
	h.start(t, ctx, tb.WorldState)

	// The first run has no previous run, so its changes are unknown.
	if run := h.next(t); run.changes != nil {
		t.Fatalf("first run changes = %+v, want nil", run.changes)
	}
	h.expectIdle(t)

	// One commit reaches the next run as exactly its quad.
	single := setQuad(t, ctx, tb.WorldState, "single/a", "single/b")
	run := h.next(t)
	if run.changes == nil || run.changes.Unknown {
		t.Fatalf("single commit changes = %+v, want known", run.changes)
	}
	if !hasQuad(run.changes, single) {
		t.Fatalf("single commit changes %+v lack %v", run.changes.Quads, single)
	}
	h.expectIdle(t)

	// Hold the next run, which sees the first commit.
	release := make(chan struct{})
	h.hold <- release
	first := setQuad(t, ctx, tb.WorldState, "batch/first", "batch/o")
	if run := h.next(t); run.changes == nil || !hasQuad(run.changes, first) {
		t.Fatalf("held run changes = %+v, want %v", run.changes, first)
	}

	// Commit more quads, and one with another predicate, while it is held.
	batch := []world.GraphQuad{
		setQuad(t, ctx, tb.WorldState, "batch/a", "batch/o"),
		setQuad(t, ctx, tb.WorldState, "batch/b", "batch/o"),
	}
	unrelated, err := tb.WorldState.CreateObject(ctx, "batch/unrelated", nil)
	world.ReleaseObjectState(unrelated)
	if err != nil {
		t.Fatal(err)
	}
	if err := tb.WorldState.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("batch/unrelated", quad.IRI("test:other-pred").String(), "batch/o", "")); err != nil {
		t.Fatal(err)
	}
	batch = append(batch, setQuad(t, ctx, tb.WorldState, "batch/c", "batch/o"))

	// Release the held run.
	close(release)

	// The next run takes every commit made since the held run began, and none
	// the previous run saw before it.
	run = h.next(t)
	if run.changes == nil || run.changes.Unknown {
		t.Fatalf("batched commits changes = %+v, want known", run.changes)
	}

	// Check each batched quad is listed, and the earlier commit is not.
	for _, q := range batch {
		if !hasQuad(run.changes, q) {
			t.Fatalf("batched commits changes %+v lack %v", run.changes.Quads, q)
		}
	}
	if hasQuad(run.changes, single) {
		t.Fatalf("batched commits changes %+v repeat an earlier commit", run.changes.Quads)
	}
	h.expectIdle(t)
}

// TestWatchLoopChangesWakeIsEmpty verifies a Wake with no World change gives
// the handler a known, empty ChangeSet.
func TestWatchLoopChangesWakeIsEmpty(t *testing.T) {
	// Run the loop to idle.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	h := newChangesHarness(tb.Logger)
	h.start(t, ctx, tb.WorldState)
	h.next(t)

	// Wake it, and expect a run with no changes.
	h.loop.Wake()
	run := h.next(t)
	if run.changes == nil || run.changes.Unknown || len(run.changes.Keys) != 0 || len(run.changes.Quads) != 0 {
		t.Fatalf("wake changes = %+v, want known and empty", run.changes)
	}
}

// TestWatchLoopChangesUnknown verifies the handler gets nil changes when the
// loop cannot say what changed: a World without a change feed, a run after an
// error, and the first run of each Execute call.
func TestWatchLoopChangesUnknown(t *testing.T) {
	// Open the World testbed.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	t.Run("no change feed", func(t *testing.T) {
		// Hide the World's change feed behind the bare WorldState interface.
		h := newChangesHarness(tb.Logger)
		h.start(t, ctx, struct{ world.WorldState }{tb.WorldState})
		h.next(t)

		// A commit runs the handler, with its changes unknown.
		setQuad(t, ctx, tb.WorldState, "nofeed/a", "nofeed/o")
		if run := h.next(t); run.changes != nil {
			t.Fatalf("no feed changes = %+v, want nil", run.changes)
		}
	})

	t.Run("after error", func(t *testing.T) {
		// Fail the run that follows the first commit.
		h := newChangesHarness(tb.Logger)
		h.start(t, ctx, tb.WorldState)
		h.next(t)
		h.fail <- struct{}{}
		setQuad(t, ctx, tb.WorldState, "err/a", "err/o")
		if run := h.next(t); run.changes == nil || run.changes.Unknown {
			t.Fatalf("failing run changes = %+v, want known", run.changes)
		}

		// The run after it starts over with no changes, and the one after that
		// again has them.
		setQuad(t, ctx, tb.WorldState, "err/b", "err/o")
		if run := h.next(t); run.changes != nil {
			t.Fatalf("run after error changes = %+v, want nil", run.changes)
		}
		after := setQuad(t, ctx, tb.WorldState, "err/c", "err/o")
		if run := h.next(t); run.changes == nil || !hasQuad(run.changes, after) {
			t.Fatalf("recovered run changes = %+v, want %v", run.changes, after)
		}
	})

	t.Run("new Execute call", func(t *testing.T) {
		// Run, stop and run the same loop again.
		h := newChangesHarness(tb.Logger)
		runCtx, stop := context.WithCancel(ctx)
		done := h.start(t, runCtx, tb.WorldState)
		h.next(t)
		stop()
		<-done

		setQuad(t, ctx, tb.WorldState, "restart/a", "restart/o")
		h.start(t, ctx, tb.WorldState)
		if run := h.next(t); run.changes != nil {
			t.Fatalf("first run after restart changes = %+v, want nil", run.changes)
		}
	})
}
