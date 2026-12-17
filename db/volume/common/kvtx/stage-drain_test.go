package kvtx

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// stageRootCount returns how many roots the store holds under stage.
func stageRootCount(t *testing.T, v *Volume, stage string) int {
	// Count the roots in one read snapshot.
	t.Helper()
	ctx := t.Context()
	var n int
	err := v.readRecords(ctx, func(rec *block_gc.Records) error {
		return rec.ListRoots(ctx, "", stage+"/", func(string, *block_gc.RootEntry) error {
			n++
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// stopStageDrain stops the Volume's idle drain, so a test drives each slice
// itself.
func stopStageDrain(t *testing.T, v *Volume) {
	t.Helper()
	v.drainCancel()
	<-v.drainDone
}

// filledStage opens a stage holding n leaf blocks named prefix and their
// number, which it adds to tr, and returns the stage, the names of its blocks
// and its release.
func filledStage(t *testing.T, v *Volume, tr testTree, prefix string, n int) (string, []string, func()) {
	// Open the stage and build its blocks.
	t.Helper()
	ctx := t.Context()
	stage, release, err := v.OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("%s%05d", prefix, i)
		tr.add(t, names[i])
	}

	// Hold every block under the stage in batches.
	for chunk := range slices.Chunk(names, 500) {
		if _, err := v.PrepareStagedBlockBatch(ctx, stage, tr.entries(chunk...)); err != nil {
			t.Fatal(err)
		}
	}
	if got := stageRootCount(t, v, stage); got != n {
		t.Fatalf("stage holds %d roots, want %d", got, n)
	}
	return stage, names, release
}

// stageQueued reports whether the Volume still knows the stage and how many
// released stages it queues.
func stageQueued(t *testing.T, v *Volume, stage string) (known bool, queued int) {
	// Read both under the lock that guards them.
	t.Helper()
	unlock, err := v.rootPinMu.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	return v.stages[stage] != nil, len(v.releasedStages)
}

// requireStageForgotten fails unless the stage holds no root, is no longer
// known, and no released stage is queued.
func requireStageForgotten(t *testing.T, v *Volume, stage string) {
	t.Helper()
	if known, queued := stageQueued(t, v, stage); known || queued != 0 {
		t.Fatalf("stage %s known = %v, queue = %d, want it forgotten", stage, known, queued)
	}
	if got := stageRootCount(t, v, stage); got != 0 {
		t.Fatalf("stage %s holds %d roots, want none", stage, got)
	}
}

// unrelatedWriter opens a stage no test releases and returns a function that
// puts one new block through it, a changing direct transaction that has
// nothing to do with the released stages and carries their release.
func unrelatedWriter(t *testing.T, v *Volume) func(n int) error {
	// Open the writer's stage, which stays open until the test ends.
	t.Helper()
	stage, release, err := v.OpenStage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Put a block named for each call through it.
	tr := testTree{}
	return func(n int) error {
		// Build the block and hold it under the stage.
		name := fmt.Sprintf("writer%d", n)
		tr.add(t, name)
		_, err := v.PrepareStagedBlockBatch(t.Context(), stage, tr.entries(name))
		return err
	}
}

// recordDrainPasses makes the Volume's idle drain report the result of each
// transaction on the returned channel, once the transaction settled. Call it
// before the release that wakes the drain.
func recordDrainPasses(v *Volume) <-chan error {
	passes := make(chan error, 64)
	v.drainPass = func(err error) { passes <- err }
	return passes
}

// TestStageReleaseBoundedPerTransaction checks that a changing transaction
// releases at most stageReleaseRoots roots of released stages, the oldest
// stage first, and that the slices release every root once: after the last
// slice the stages are forgotten and, past the grace period, the collector
// frees every block they held.
func TestStageReleaseBoundedPerTransaction(t *testing.T) {
	// Release a stage of 2,500 blocks, then a younger one of 10.
	v, clk := newLivenessVolume(t, true)
	stopStageDrain(t, v)
	tr := testTree{}
	older, olderNames, releaseOlder := filledStage(t, v, tr, "A", 2500)
	younger, youngerNames, releaseYounger := filledStage(t, v, tr, "B", 10)
	releaseOlder()
	releaseYounger()

	// Open the writer that carries the slices.
	write := unrelatedWriter(t, v)

	// Each unrelated writer releases at most one slice, from the oldest
	// stage: the younger stage waits until the older one's slices leave room.
	for i, want := range []struct{ older, younger int }{{1476, 10}, {452, 10}, {0, 0}} {
		if err := write(i); err != nil {
			t.Fatal(err)
		}
		if got := stageRootCount(t, v, older); got != want.older {
			t.Fatalf("slice %d: older stage holds %d roots, want %d", i, got, want.older)
		}
		if got := stageRootCount(t, v, younger); got != want.younger {
			t.Fatalf("slice %d: younger stage holds %d roots, want %d", i, got, want.younger)
		}
	}

	// Both stages are forgotten, and nothing they held is leaked.
	requireStageForgotten(t, v, older)
	requireStageForgotten(t, v, younger)
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireStored(t, v, tr, false, append(olderNames, youngerNames...)...)
}

// TestStageReleaseRollbackKeepsSlice checks that a changing transaction that
// fails to commit after it took a slice of a released stage returns the slice:
// the roots stay held and queued at the cursor the last commit left, and the
// next committing transaction releases the same roots, none twice and none
// lost.
func TestStageReleaseRollbackKeepsSlice(t *testing.T) {
	// Release a stage of 2,500 blocks on a store whose commits can fail.
	store := &testStore{Store: newGuardedStore(t)}
	v, clk := openLivenessVolume(t, store, true)
	stopStageDrain(t, v)
	tr := testTree{}
	stage, names, release := filledStage(t, v, tr, "R", 2500)
	release()

	// Name the fault, the writer and the stage's cursor.
	injected := errors.New("injected commit failure")
	fail := func(err error) {
		store.mu.Lock()
		store.errorCommit = err
		store.mu.Unlock()
	}
	write := unrelatedWriter(t, v)
	cursor := func() string {
		unlock, err := v.rootPinMu.Lock(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		return v.stages[stage].drained
	}

	// A writer whose commit fails releases nothing and loses nothing.
	fail(injected)
	if err := write(0); !errors.Is(err, injected) {
		t.Fatalf("failed writer: %v, want the injected failure", err)
	}
	fail(nil)
	if got := stageRootCount(t, v, stage); got != 2500 {
		t.Fatalf("after a failed commit the stage holds %d roots, want 2500", got)
	}
	if known, queued := stageQueued(t, v, stage); !known || queued != 1 || cursor() != "" {
		t.Fatalf("after a failed commit stage known = %v, queue = %d, cursor %q; want it queued at the start", known, queued, cursor())
	}

	// The next writer releases the first slice and moves the cursor.
	if err := write(1); err != nil {
		t.Fatal(err)
	}
	if got := stageRootCount(t, v, stage); got != 1476 {
		t.Fatalf("after one slice the stage holds %d roots, want 1476", got)
	}
	moved := cursor()
	if moved == "" {
		t.Fatal("the cursor did not move after a committed slice")
	}

	// A failed commit of the second slice leaves the roots and the cursor.
	fail(injected)
	if err := write(2); !errors.Is(err, injected) {
		t.Fatalf("failed writer: %v, want the injected failure", err)
	}
	fail(nil)
	if got := stageRootCount(t, v, stage); got != 1476 || cursor() != moved {
		t.Fatalf("after a failed second slice: %d roots, cursor %q, want 1476 and %q", got, cursor(), moved)
	}

	// The remaining slices release the rest, and nothing is leaked.
	for i, want := range []int{452, 0} {
		if err := write(3 + i); err != nil {
			t.Fatal(err)
		}
		if got := stageRootCount(t, v, stage); got != want {
			t.Fatalf("slice %d: stage holds %d roots, want %d", i+3, got, want)
		}
	}
	requireStageForgotten(t, v, stage)
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireStored(t, v, tr, false, names...)
}

// TestStageIdleDrainReleasesInSlices checks that a Volume with no writer
// drains a released stage on its own, one slice of at most stageReleaseRoots
// roots per transaction, and that the drain stops with Close, also in the
// middle of a slice.
func TestStageIdleDrainReleasesInSlices(t *testing.T) {
	// Drain a stage of 2,500 blocks, holding each transaction at its open to
	// read the roots between slices.
	t.Run("slices", func(t *testing.T) {
		store := &testStore{Store: newGuardedStore(t)}
		v, clk := openLivenessVolume(t, store, true)
		tr := testTree{}
		stage, names, release := filledStage(t, v, tr, "D", 2500)
		passes := recordDrainPasses(v)
		held := store.arm(t)
		release()

		// Each slice commits before the next transaction opens.
		wants := []int{2500, 1476, 452}
		for i, want := range wants {
			<-held.started
			if got := stageRootCount(t, v, stage); got != want {
				t.Fatalf("stage holds %d roots at the start of a slice, want %d", got, want)
			}
			next := held
			if i+1 < len(wants) {
				next = store.arm(t)
			}
			held.unblock()
			held = next
		}

		// The drain ends with the stage forgotten, and nothing is leaked.
		for range wants {
			if err := <-passes; err != nil {
				t.Fatalf("drain pass: %v", err)
			}
		}
		requireStageForgotten(t, v, stage)
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, false, names...)
	})

	// Close stops a drain whose transaction waits for the writer.
	t.Run("close", func(t *testing.T) {
		store := &testStore{Store: newGuardedStore(t)}
		v, _ := openLivenessVolume(t, store, false)
		tr := testTree{}
		_, _, release := filledStage(t, v, tr, "C", 2500)
		held := store.arm(t)
		release()
		<-held.started

		// Close returns although the drain's transaction never opened.
		closed := make(chan error, 1)
		go func() { closed <- v.Close() }()
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Close did not return while the drain waited for the writer")
		}
		select {
		case <-v.drainDone:
		default:
			t.Fatal("the drain still runs after Close")
		}
	})
}

// stageRootNames returns the names of the roots the store holds under stage,
// in the order a release slices them.
func stageRootNames(t *testing.T, v *Volume, stage string) []string {
	// List the roots in one read snapshot.
	t.Helper()
	ctx := t.Context()
	var names []string
	err := v.readRecords(ctx, func(rec *block_gc.Records) error {
		return rec.ListRoots(ctx, "", stage+"/", func(name string, _ *block_gc.RootEntry) error {
			names = append(names, name)
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// TestStageReleaseRefusesInFlightWriter checks that a put that passed the
// stage's open check and waits for the writer while the stage is released
// cannot land a root behind the cursor of the drain's first slice: the put is
// refused, and every root of the stage is released.
func TestStageReleaseRefusesInFlightWriter(t *testing.T) {
	// Hold 1,500 roots under a stage, and pick a block whose root sorts
	// inside the first slice.
	store := &testStore{Store: newGuardedStore(t)}
	v, clk := openLivenessVolume(t, store, true)
	tr := testTree{}
	stage, names, release := filledStage(t, v, tr, "F", 1500)
	boundary := stageRootNames(t, v, stage)[stageReleaseRoots-1]
	late := ""
	for i := 0; late == ""; i++ {
		if i == 1000 {
			t.Fatal("no block's root sorts inside the first slice")
		}
		name := fmt.Sprintf("late%d", i)
		if tr.add(t, name); refRootName(stage, tr[name].Ref) < boundary {
			late = name
		}
	}

	// Start the put and hold it at the writer, after its open check.
	passes := recordDrainPasses(v)
	held := store.arm(t)
	landed := make(chan error, 1)
	go func() {
		_, err := v.PrepareStagedBlockBatch(t.Context(), stage, tr.entries(late))
		landed <- err
	}()
	<-held.started

	// Release the stage: the drain releases its first slice, past the put's
	// root, while the put waits.
	release()
	if err := <-passes; err != nil {
		t.Fatalf("first drain pass: %v", err)
	}

	// The put reaches the writer after the cursor moved, and is refused.
	held.unblock()
	if err := <-landed; !errors.Is(err, block.ErrStageReleased) {
		t.Fatalf("put through the released stage: %v, want ErrStageReleased", err)
	}

	// The drain releases the rest, and no root is left behind.
	if err := <-passes; err != nil {
		t.Fatalf("second drain pass: %v", err)
	}
	requireStageForgotten(t, v, stage)
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireStored(t, v, tr, false, append(names, late)...)
}

// TestStageIdleDrainRetriesAfterError checks that a drain whose transaction
// fails rolls its slice back, retries after its backoff while the failure
// lasts, and releases every root once the store recovers.
func TestStageIdleDrainRetriesAfterError(t *testing.T) {
	// Shorten the retry, then release a stage of 1,500 blocks on a store whose
	// commits fail.
	oldMin, oldMax := stageDrainRetryMin, stageDrainRetryMax
	stageDrainRetryMin, stageDrainRetryMax = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { stageDrainRetryMin, stageDrainRetryMax = oldMin, oldMax })
	store := &testStore{Store: newGuardedStore(t)}
	v, clk := openLivenessVolume(t, store, true)
	tr := testTree{}
	stage, names, release := filledStage(t, v, tr, "E", 1500)
	passes := recordDrainPasses(v)
	injected := errors.New("injected commit failure")
	store.mu.Lock()
	store.errorCommit = injected
	store.mu.Unlock()
	release()

	// Several passes fail and roll back, with no wake between them.
	for range 3 {
		if err := <-passes; !errors.Is(err, injected) {
			t.Fatalf("drain pass: %v, want the injected failure", err)
		}
	}
	if got := stageRootCount(t, v, stage); got != 1500 {
		t.Fatalf("after failed passes the stage holds %d roots, want 1500", got)
	}
	if known, _ := stageQueued(t, v, stage); !known {
		t.Fatal("a failed pass forgot the stage")
	}

	// The store recovers: two slices release the rest. A pass already open
	// may still fail.
	store.mu.Lock()
	store.errorCommit = nil
	store.mu.Unlock()
	for released := 0; released < 2; {
		switch err := <-passes; {
		case err == nil:
			released++
		case !errors.Is(err, injected):
			t.Fatalf("drain pass: %v", err)
		}
	}
	requireStageForgotten(t, v, stage)
	clk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireStored(t, v, tr, false, names...)
}
