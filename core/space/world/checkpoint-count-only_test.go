//go:build !goscript

package space_world_test

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// TestCheckpointCountOnly runs the same writes on a Space in three checkpoint
// modes, on a device that loses power: by count only, by count with a
// deadline (the stand-in for a backend's long deadline), and with the default
// deadline. Each run writes a heavy burst and cuts power before it settles,
// writes a second burst and settles it, then writes sparse edits below the
// count and cuts power while they sit above the checkpoint, then writes past
// the count and cuts once more. Before each engine start after a cut, the
// Volume frees every block no durable hold keeps. Every acknowledged write
// must read back after each boot at the same World seqno, and a boot may
// replay only the operations above the later of the checkpoint and the saved
// replay cursor. A burst checkpoints at most once per
// sobject.MinCheckpointOperations writes plus once per started deadline. By
// count only, sparse edits stay above the checkpoint until the count; with a
// deadline, they are checkpointed within it. Reads beside the writes are
// timed for the log, with the World page bytes stored per write. Its three
// trials wait out checkpoint deadlines and take almost two minutes under
// GoScript, so it runs only under Go.
func TestCheckpointCountOnly(t *testing.T) {
	t.Run("count-only", func(t *testing.T) { runCheckpointTrial(t, checkpointMode{countOnly: true}) })
	t.Run("count-with-deadline", func(t *testing.T) { runCheckpointTrial(t, checkpointMode{deadline: time.Second}) })
	t.Run("default-deadline", func(t *testing.T) { runCheckpointTrial(t, checkpointMode{}) })
}

// checkpointMode is the provider's checkpoint config for one trial.
type checkpointMode struct {
	// countOnly sets checkpoint_count_only.
	countOnly bool
	// deadline sets checkpoint_deadline, zero for the default.
	deadline time.Duration
}

// wait returns the deadline the mode checkpoints at, zero for none.
func (m checkpointMode) wait() time.Duration {
	switch {
	case m.countOnly:
		return 0
	case m.deadline != 0:
		return m.deadline
	default:
		return sobject.CheckpointDeadline
	}
}

// checkpointTrial is one run of TestCheckpointCountOnly.
type checkpointTrial struct {
	// t is the test.
	t *testing.T
	// ctx bounds the run.
	ctx context.Context
	// mode is the checkpoint mode.
	mode checkpointMode
	// f is the Space on a device.
	f *adapterFixture
	// eng and engRef are the running engine.
	eng    world.Engine
	engRef interface{ Release() }
	// acked are the keys whose write returned without an error.
	acked []string
	// seqno is the World seqno after the last acknowledged write.
	seqno uint64
}

// runCheckpointTrial runs TestCheckpointCountOnly in one checkpoint mode.
func runCheckpointTrial(t *testing.T, mode checkpointMode) {
	// Boot a Space on a device that loses power, and seed it to a checkpoint.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	opts := fixtureOpts{dev: device.NewMemory(), frees: true, countOnly: mode.countOnly}
	if mode.deadline != 0 {
		opts.deadline = mode.deadline.String()
	}
	f := newAdapterFixtureOn(t, opts)

	// Start the engine and seed past the count.
	tr := &checkpointTrial{t: t, ctx: ctx, mode: mode, f: f}
	tr.eng, tr.engRef = f.start(t)
	defer func() { tr.engRef.Release() }()
	for i := range 2 * sobject.MinCheckpointOperations {
		tr.write("seed-" + strconv.Itoa(i))
	}
	tr.settle()

	// A heavy burst, with reads beside it, then a cut before it settles.
	tr.burst("heavy-cut")
	tr.cut("heavy burst", 1)

	// A second burst settles before the next cut.
	start := tr.settle()
	pages := world_block.StoredPages.Snapshot()
	elapsed := tr.burst("heavy-settled")
	ev := tr.settle()
	heights := ev.Checkpoint.GetHeight() - start.Checkpoint.GetHeight()
	t.Logf("heavy: %d writes in %v, %d checkpoints, %d World page bytes stored per write", heavyWrites, elapsed.Round(time.Millisecond), heights, storedBytes(pages)/heavyWrites)
	limit := uint64(heavyWrites / sobject.MinCheckpointOperations)
	if wait := mode.wait(); wait != 0 {
		limit += 1 + uint64(elapsed/wait)
	}
	if heights > limit {
		t.Fatalf("%d checkpoints for %d writes in %v, want at most %d", heights, heavyWrites, elapsed, limit)
	}

	// Steady writes at be-7's rate of about eight a second, where the default
	// deadline stores a World before the count.
	start = ev
	pages = world_block.StoredPages.Snapshot()
	for i := range steadyWrites {
		tr.write("steady-" + strconv.Itoa(i))
		time.Sleep(steadyGap)
	}
	ev = tr.settle()
	heights = ev.Checkpoint.GetHeight() - start.Checkpoint.GetHeight()
	t.Logf("steady: %d writes, %d checkpoints, %d World page bytes stored per write", steadyWrites, heights, storedBytes(pages)/steadyWrites)
	if mode.countOnly && heights > steadyWrites/sobject.MinCheckpointOperations {
		t.Fatalf("%d checkpoints for %d steady writes by count only, want at most %d", heights, steadyWrites, steadyWrites/sobject.MinCheckpointOperations)
	}

	// Sparse edits below the count, read beside.
	before := ev.Checkpoint.GetHeight()
	sparse := sobject.MinCheckpointOperations - 1 - ev.Stable
	reads := tr.timedReads(func() {
		for i := range sparse {
			tr.write("sparse-" + strconv.Itoa(i))
			time.Sleep(50 * time.Millisecond)
		}
	})
	tr.logReads("sparse", reads)

	// By count only they stay above the checkpoint; a deadline stores them.
	waited := time.Now()
	ev = tr.settle()
	if mode.countOnly && (ev.Checkpoint.GetHeight() != before || ev.Stable != sobject.MinCheckpointOperations-1) {
		t.Fatalf("sparse edits: checkpoint height %d with %d stable above, want %d with %d", ev.Checkpoint.GetHeight(), ev.Stable, before, sobject.MinCheckpointOperations-1)
	}
	if !mode.countOnly {
		t.Logf("sparse: checkpointed %v after the last edit", time.Since(waited).Round(time.Millisecond))
	}
	tr.cut("sparse edits", 2)

	// One more write reaches the count. Settle and cut once more.
	tr.write("count")
	ev = tr.settle()
	if mode.countOnly && ev.Checkpoint.GetHeight() == before {
		t.Fatal("the write that reached the count stored no checkpoint")
	}
	tr.cut("settled", 3)
}

// heavyWrites is the number of writes in a heavy burst.
const heavyWrites = 8 * sobject.MinCheckpointOperations

// steadyWrites and steadyGap are the steady writes and the pause after each,
// near be-7's 8.8 World revisions a second.
const (
	steadyWrites = 2 * sobject.MinCheckpointOperations
	steadyGap    = 110 * time.Millisecond
)

// burst writes heavyWrites objects named with prefix back to back, with
// reads beside them, logs the reads and returns how long the writes took.
func (tr *checkpointTrial) burst(prefix string) time.Duration {
	// Write and read, then log the reads.
	start := time.Now()
	reads := tr.timedReads(func() {
		for i := range heavyWrites {
			tr.write(prefix + "-" + strconv.Itoa(i))
		}
	})
	elapsed := time.Since(start)
	tr.logReads(prefix, reads)
	return elapsed
}

// write creates key in one transaction and notes it when the write returns.
func (tr *checkpointTrial) write(key string) {
	// Create the object.
	t := tr.t
	t.Helper()
	err := world.ExecTransaction(tr.ctx, tr.eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		return err
	})
	if err != nil {
		t.Fatalf("write %s: %v", key, err)
	}

	// Note it and the seqno it reached.
	tr.acked = append(tr.acked, key)
	seqno, err := tr.eng.GetSeqno(tr.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tr.seqno = seqno
}

// settle waits until the owner placed every operation and none is owed a
// checkpoint: fewer than sobject.MinCheckpointOperations stable by count
// only, none with a deadline. It returns the order.
func (tr *checkpointTrial) settle() *sobject.OrderEvent {
	above := 1
	if tr.mode.countOnly {
		above = sobject.MinCheckpointOperations
	}
	return tr.order(func(ev *sobject.OrderEvent) bool {
		return ev.Stable == len(ev.Order) && ev.Stable < above
	})
}

// order waits for an order that done accepts, and returns it.
func (tr *checkpointTrial) order(done func(*sobject.OrderEvent) bool) *sobject.OrderEvent {
	// Watch the readable state.
	t := tr.t
	t.Helper()
	states, release, err := tr.f.space(t).AccessSharedObjectState(tr.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Read the order of each snapshot until one is done.
	var ev *sobject.OrderEvent
	_, err = states.WaitValueWithValidator(tr.ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		// Skip a missing snapshot.
		if snap == nil {
			return false, nil
		}
		var err error
		ev, err = sobject.ReadOrder(tr.ctx, snap)
		return err == nil && done(ev), err
	}, nil)
	if err != nil {
		t.Fatalf("waiting for the order: %v", err)
	}
	return ev
}

// cut cuts power, frees what no durable hold keeps, and boots the engine
// again. Every acknowledged write must read back at the seqno it reached,
// and the boot may replay only the operations above the later of the
// checkpoint and the saved replay cursor.
func (tr *checkpointTrial) cut(phase string, seed uint64) {
	// Cut power, then collect before the engine holds anything.
	t := tr.t
	t.Helper()
	tr.engRef.Release()
	tr.f.powerCut(t, seed)
	tr.f.collect(t)

	// Count the operations the boot replays.
	so := tr.f.space(t)
	ev := tr.order(func(*sobject.OrderEvent) bool { return true })
	cursor, err := space_world.ReadSavedCursor(tr.ctx, so)
	if err != nil {
		t.Fatal(err)
	}
	replays := len(ev.Order)
	if cursor.GetHeight() == ev.Checkpoint.GetHeight() {
		replays -= min(len(cursor.GetOutcomes()), replays)
	}

	// Boot and read every acknowledged write.
	start := time.Now()
	tr.eng, tr.engRef = tr.f.start(t)
	if err := hasObjects(tr.ctx, tr.eng, tr.acked...); err != nil {
		t.Fatalf("%s: an acknowledged write is gone after the cut: %v; %s", phase, err, tr.f.collectReport(tr.ctx))
	}
	elapsed := time.Since(start)
	seqno, err := tr.eng.GetSeqno(tr.ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Check the seqno and the replay bound.
	if seqno != tr.seqno {
		t.Fatalf("%s: World seqno %d after the cut, want %d", phase, seqno, tr.seqno)
	}
	t.Logf("%s: cut at checkpoint height %d with %d operations above, replayed %d, read %d writes after %v", phase, ev.Checkpoint.GetHeight(), len(ev.Order), replays, len(tr.acked), elapsed.Round(time.Millisecond))
	if bound := sobject.MinCheckpointOperations + space_world.ReplayCursorOperations; replays > bound {
		t.Fatalf("%s: the boot replays %d operations, want at most %d", phase, replays, bound)
	}
}

// timedReads runs writes while a reader reads the first seed object in a
// loop, and returns each read's duration.
func (tr *checkpointTrial) timedReads(writes func()) []time.Duration {
	// Read until the writes end.
	var reads []time.Duration
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			start := time.Now()
			if err := hasObjects(tr.ctx, tr.eng, "seed-0"); err != nil {
				tr.t.Error(err)
				return
			}
			reads = append(reads, time.Since(start))
			time.Sleep(time.Millisecond)
		}
	})
	writes()
	close(done)
	wg.Wait()
	return reads
}

// logReads logs the median, the 99th percentile and the longest of reads.
func (tr *checkpointTrial) logReads(phase string, reads []time.Duration) {
	if len(reads) == 0 {
		tr.t.Fatalf("%s: no reads", phase)
	}
	slices.Sort(reads)
	tr.t.Logf("%s: %d reads, median %v, p99 %v, max %v", phase, len(reads), reads[len(reads)/2], reads[len(reads)*99/100], reads[len(reads)-1])
}

// storedBytes returns the World page bytes stored since before.
func storedBytes(before map[world_block.PageKey]world_block.PageCount) int64 {
	var total int64
	for key, n := range world_block.StoredPages.Snapshot() {
		total += n.Bytes - before[key].Bytes
	}
	return total
}
