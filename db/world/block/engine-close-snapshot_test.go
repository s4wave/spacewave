package world_block

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// closeTestTimeout bounds each wait of the Close tests, which only a lost
// wakeup reaches.
const closeTestTimeout = 10 * time.Second

// newCloseTestCursor returns a logger and an empty World cursor on a testbed
// that both end with t.
func newCloseTestCursor(t *testing.T) (*logrus.Entry, *bucket_lookup.Cursor) {
	// Open a quiet testbed.
	t.Helper()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(t.Context(), le, testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Build an empty World cursor.
	base, err := tb.BuildEmptyCursor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.Release)
	return le, base
}

// openCloseTestSnapshot opens an engine at base and a read snapshot on it.
func openCloseTestSnapshot(t *testing.T, le *logrus.Entry, base *bucket_lookup.Cursor) (*Engine, *EngineTx) {
	// Open the engine, which the test closes again at the latest when it ends.
	t.Helper()
	eng, err := NewEngine(t.Context(), le, base, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	// Open the snapshot.
	rtx, err := eng.NewBlockEngineTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	return eng, rtx
}

// receive returns the next value of ch, failing t with what if none comes.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(closeTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// TestCloseWakesSnapshotWaiters checks that Close wakes a waiter that counted
// an open read snapshot. WaitIdle reads the snapshots before the writer state,
// so if Close detaches and drains them between the two reads, only the
// snapshot broadcast is left to wake it.
func TestCloseWakesSnapshotWaiters(t *testing.T) {
	// Count the open snapshot and take the wait for its change, as WaitIdle
	// does first.
	le, base := newCloseTestCursor(t)
	eng, rtx := openCloseTestSnapshot(t, le, base)
	defer rtx.Discard()
	snap := eng.snapBcast.Lock()
	snaps, wait := len(eng.snapshotTxs), snap.WaitCh()
	snap.Unlock()
	if snaps != 1 {
		t.Fatalf("engine has %d open snapshots, want 1", snaps)
	}

	// Close the engine and require the wake.
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	receive(t, wait, "Close to wake a waiter on its snapshots")
}

// TestWaitIdleDuringClose runs WaitIdle against Close with a read snapshot
// open. Every WaitIdle must return once Close has discarded the snapshot.
func TestWaitIdleDuringClose(t *testing.T) {
	le, base := newCloseTestCursor(t)
	for range 64 {
		// Start waiters on an engine with an open snapshot.
		eng, rtx := openCloseTestSnapshot(t, le, base)
		const waiters = 4
		start, idle := make(chan struct{}), make(chan error, waiters)
		ctx, cancel := context.WithTimeout(t.Context(), closeTestTimeout)
		for range waiters {
			go func() {
				<-start
				idle <- eng.WaitIdle(ctx)
			}()
		}

		// Close the engine as they wait, and require each to return.
		close(start)
		if err := eng.Close(); err != nil {
			t.Fatal(err)
		}
		for range waiters {
			if err := <-idle; err != nil {
				t.Fatalf("WaitIdle did not return after Close: %v", err)
			}
		}
		cancel()
		rtx.Discard()
	}
}

// TestCloseJoinsRefusedReadOpen checks that a read open that finds the engine
// closed stays counted until it released its snapshot, so neither Close nor
// WaitIdle returns while the release still uses the engine's stores.
func TestCloseJoinsRefusedReadOpen(t *testing.T) {
	// Return a snapshot to the state openReadTx builds before registering it.
	le, base := newCloseTestCursor(t)
	eng, rtx := openCloseTestSnapshot(t, le, base)
	snap := eng.snapBcast.Lock()
	delete(eng.snapshotTxs, rtx)
	eng.opening++
	snap.Unlock()

	// Stop the release of the snapshot's head until the gate opens.
	held := rtx.readHead.Load()
	releasing, gate := make(chan struct{}), make(chan struct{})
	rtx.readHead.Store(newHeldHead(held.root, func() {
		close(releasing)
		<-gate
		held.release()
	}))

	// Close the engine up to its wait for the open.
	closed := make(chan error, 1)
	go func() { closed <- eng.Close() }()
	receive(t, eng.closing.Done(), "Close to begin")
	for refused := false; !refused; {
		locked := eng.bcast.Lock()
		snap := eng.snapBcast.Lock()
		refused = eng.snapClosed
		snap.Unlock()
		locked.Unlock()
	}

	// Let the open find the engine closed and begin its release.
	opened := make(chan error, 1)
	go func() { opened <- eng.registerSnapshot(rtx) }()
	receive(t, releasing, "the refused open to release its head")

	// Require the open to still count, and Close to still wait for it.
	snap = eng.snapBcast.Lock()
	opening := eng.opening
	snap.Unlock()
	if opening != 1 {
		t.Errorf("a refused open that is releasing counts as %d opens, want 1", opening)
	}
	select {
	case <-closed:
		t.Error("Close returned while a refused open was releasing")
	default:
	}
	idleCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := eng.WaitIdle(idleCtx); err == nil {
		t.Error("WaitIdle returned while a refused open was releasing")
	}

	// Finish the release, and require the open, Close and WaitIdle to end.
	close(gate)
	if err := receive(t, opened, "the refused open"); err != ErrEngineClosed {
		t.Errorf("the refused open returned %v, want %v", err, ErrEngineClosed)
	}
	if err := receive(t, closed, "Close"); err != nil {
		t.Error(err)
	}
	ctx, cancelIdle := context.WithTimeout(t.Context(), closeTestTimeout)
	defer cancelIdle()
	if err := eng.WaitIdle(ctx); err != nil {
		t.Errorf("WaitIdle after Close: %v", err)
	}
}

// TestReadOpensDuringClose opens read snapshots while Close runs. Under the
// race detector it checks that each open either succeeds or reports the engine
// closed, and that the engine is idle once Close returns.
func TestReadOpensDuringClose(t *testing.T) {
	le, base := newCloseTestCursor(t)
	for range 64 {
		// Open snapshots until the engine refuses them.
		eng, rtx := openCloseTestSnapshot(t, le, base)
		const openers = 4
		ended := make(chan error, openers)
		for range openers {
			go func() {
				for {
					tx, err := eng.NewBlockEngineTransaction(t.Context(), false)
					if err != nil {
						ended <- err
						return
					}
					tx.Discard()
				}
			}()
		}

		// Close the engine meanwhile. No open or release may outlive Close.
		if err := eng.Close(); err != nil {
			t.Fatal(err)
		}
		for range openers {
			if err := receive(t, ended, "an open to be refused"); err != ErrEngineClosed {
				t.Fatalf("an open during Close returned %v, want %v", err, ErrEngineClosed)
			}
		}
		rtx.Discard()
		ctx, cancel := context.WithTimeout(t.Context(), closeTestTimeout)
		if err := eng.WaitIdle(ctx); err != nil {
			t.Fatalf("WaitIdle after Close: %v", err)
		}
		cancel()
	}
}

// TestCloseEndsOwnDecodedScope checks that Close ends the decoded-block scope
// NewEngine opened, and leaves open one the root cursor's owner brought.
func TestCloseEndsOwnDecodedScope(t *testing.T) {
	for _, owned := range []bool{true, false} {
		// Store a block to read through the scope.
		le, base := newCloseTestCursor(t)
		btx, bcs := base.BuildTransaction(nil)
		bcs.SetBlock(block_mock.NewExample("decoded"), true)
		ref, _, err := btx.Write(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}

		// Open an engine on a cursor with or without a scope of its own.
		root := base.Clone()
		if !owned {
			root.SetDecodedBlockCache(block.NewDecodedBlockCache())
		}
		eng, err := NewEngine(t.Context(), le, root, nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		scope := root.GetDecodedBlockCache()
		if scope == nil {
			t.Fatal("the engine has no decoded-block scope")
		}

		// Count the blocks a read of ref through the scope takes from the store.
		read := func() uint64 {
			ctx, counter := block.WithReadCounter(t.Context())
			cursor := base.Clone()
			defer cursor.Release()
			cursor.SetDecodedBlockCache(scope)
			_, bcs := cursor.BuildTransactionAtRef(nil, ref)
			if _, err := block_mock.UnmarshalExample(ctx, bcs); err != nil {
				t.Fatal(err)
			}
			return counter.Snapshot().BlockReadCount
		}

		// Warm the scope, then close the engine.
		read()
		if n := read(); n != 0 {
			t.Fatalf("a warm scope read %d blocks, want 0", n)
		}
		if err := eng.Close(); err != nil {
			t.Fatal(err)
		}

		// Require only the engine's own scope to have ended.
		if n := read(); (n != 0) != owned {
			t.Errorf("owned %v: a read after Close took %d blocks from the store", owned, n)
		}
		if !owned {
			scope.Close()
		}
	}
}

// TestCloseEndsScanInProgress closes an engine while a snapshot streams graph
// quads under a context nobody cancels. The stream ends at its next quad, so
// Close returns without waiting for the rest.
func TestCloseEndsScanInProgress(t *testing.T) {
	// Link three objects to a hub.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	engine := newRetirementTestEngine(t, ctx, nil)
	writer, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Discard()
	keys := []string{"hub", "a", "b", "c"}
	for _, key := range keys {
		obj, err := writer.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range keys[1:] {
		if err := writer.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, "hub", "hub", "")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Stream the links, closing the engine at the first.
	reader, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Discard()
	closed := make(chan error, 1)
	var seen int
	err = reader.IterateGraphQuads(context.WithoutCancel(ctx), world.NewGraphQuadWithKeys("", "hub", "", ""), func(world.GraphQuad) error {
		if seen++; seen == 1 {
			go func() { closed <- engine.Close() }()
			<-engine.closing.Done()
		}
		return nil
	})
	if !errors.Is(err, tx.ErrDiscarded) || seen != 1 {
		t.Fatalf("the stream delivered %d quads and ended with %v, want 1 and %v", seen, err, tx.ErrDiscarded)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}
