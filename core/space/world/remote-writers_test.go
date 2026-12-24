package space_world_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource "github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	sdk_world_engine "github.com/s4wave/spacewave/sdk/world/engine"
)

// remoteWriterCalls is how many World calls one GLaDOS write made under the
// writer on average in the December 22 production trace.
const remoteWriterCalls = 43

// remoteWrite runs one write as a remote client drives it: calls sequential
// World reads of the writer's own records, each preceded by one round trip,
// then an update of its record. The transaction is leased, as the Resource
// server leases every client's write.
func remoteWrite(ctx context.Context, eng world.Engine, key, value string, calls int, roundTrip time.Duration) error {
	return world.ExecTransaction(world.WithWriterLease(ctx), eng, true, func(ctx context.Context, ws world.WorldState) error {
		for range calls {
			if roundTrip != 0 {
				time.Sleep(roundTrip)
			}
			obj, _, err := ws.GetObject(ctx, key)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(block_mock.NewExample(value), true)
			return nil
		})
		return err
	})
}

// flushDelay stands in for the time one SharedObject state write took in the
// December 22 production traces.
const flushDelay = 14 * time.Millisecond

// writerModes are the ways an engine serves a remote client's write. It holds
// the writer slot from open to commit, or runs the write on a fork, or also
// moves held roots in the durable step, or also writes waiting operations
// together.
var writerModes = []struct{ name, fork, deferred, grouped string }{
	{"slot", "off", "off", "off"},
	{"fork", "on", "off", "off"},
	{"fork+defer", "on", "on", "off"},
	{"fork+defer+group", "on", "on", "on"},
}

// writerLoads are the concurrent writers measured. records is how many records
// they share, long how many of them make four times the calls, and hot how many
// all write the first record, as every session on one account writes that
// account's usage reading.
var writerLoads = []struct {
	writers, records, long, hot int
}{
	{64, 64, 0, 0},
	{64, 16, 0, 0},
	{64, 64, 4, 0},
	{64, 64, 0, 13},
}

// TestRemoteWriterThroughput reports committed writes per second in each mode,
// for writers that each update their own record, for four writers to every
// record, for a few writers much longer than the rest, and for a fifth of them
// on one record.
// SPACEWAVE_WRITER_BENCH selects it, since it measures rather than checks.
func TestRemoteWriterThroughput(t *testing.T) {
	// Run only when asked.
	if os.Getenv("SPACEWAVE_WRITER_BENCH") == "" {
		t.Skip("SPACEWAVE_WRITER_BENCH is unset")
	}
	const window, roundTrip = 5 * time.Second, 4 * time.Millisecond
	for _, mode := range writerModes {
		t.Run(mode.name, func(t *testing.T) {
			// Start an engine holding a record for each writer.
			t.Setenv(space_world.ForkedWritesEnv, mode.fork)
			t.Setenv(space_world.DeferredRootMoveEnv, mode.deferred)
			t.Setenv(space_world.GroupedWritesEnv, mode.grouped)
			f := newAdapterFixtureOn(t, fixtureOpts{dev: device.NewMemory(), frees: true, flushDelay: flushDelay})
			eng, ref := f.start(t)
			defer ref.Release()
			createWriterRecords(t, eng, 64)
			for load, c := range writerLoads {
				// Run the writers for the window and collect each write's
				// latency. Each stores content of its own: equal records share
				// a block, whose later writes move no held root.
				var mtx sync.Mutex
				var took, tookLong []time.Duration
				var gaveUp atomic.Int64
				var wg sync.WaitGroup
				before := forkOutcomes(f)
				start := time.Now()
				for i := range c.writers {
					calls := remoteWriterCalls
					if i < c.long {
						calls *= 4
					}
					record := i % c.records
					if i < c.hot {
						record = 0
					}
					wg.Go(func() {
						for n := 0; time.Since(start) < window; n++ {
							// Count a write that lost every rerun, and fail on
							// any other error.
							began := time.Now()
							err := remoteWrite(t.Context(), eng, writerKey(record), fmt.Sprint(load, i, n), calls, roundTrip)
							if world.IsSuperseded(err) {
								gaveUp.Add(1)
								continue
							}
							if err != nil {
								t.Errorf("writer %d: %v", i, err)
								return
							}
							mtx.Lock()
							if i < c.long {
								tookLong = append(tookLong, time.Since(began))
							}
							took = append(took, time.Since(began))
							mtx.Unlock()
						}
					})
				}
				wg.Wait()

				// Report the committed writes and what the forks met.
				elapsed := time.Since(start)
				slices.Sort(took)
				slices.Sort(tookLong)
				if len(took) == 0 {
					t.Fatal("no write committed")
				}
				var longest time.Duration
				if len(tookLong) != 0 {
					longest = tookLong[len(tookLong)-1]
				}
				after := forkOutcomes(f)
				t.Logf("mode=%-16s writers=%-3d records=%-3d hot=%-2d writes=%-5d %7.1f writes/s  p50=%-8s p99=%-8s gave-up=%d forks committed=%d touched=%d unlisted=%d held=%d long=%d max=%s",
					mode.name, c.writers, c.records, c.hot, len(took), float64(len(took))/elapsed.Seconds(),
					took[len(took)/2].Round(100*time.Microsecond), took[len(took)*99/100].Round(100*time.Microsecond), gaveUp.Load(),
					after[0]-before[0], after[1]-before[1], after[2]-before[2], after[3]-before[3], len(tookLong), longest.Round(time.Millisecond))
			}
		})
	}
}

// forkOutcomes returns how many of the Space's remote writes committed from a
// fork, were refused for a changed read, were refused because the changes were
// not listed, and held the writer slot.
func forkOutcomes(f *adapterFixture) [4]uint64 {
	stats := world_block.GetForkedWriteStats(f.ref.GetProviderResourceRef().GetId())
	return [4]uint64{stats.Committed.Load(), stats.Touched.Load(), stats.Unlisted.Load(), stats.Held.Load()}
}

// writerKey names a writer's record.
func writerKey(i int) string { return "writer-" + strconv.Itoa(i) }

// createWriterRecords creates n records holding zero.
func createWriterRecords(t *testing.T, eng world.Engine, n int) {
	t.Helper()
	err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
		for i := range n {
			if err := setRecord(ctx, ws, writerKey(i), 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// setRecord writes value to the record at key, creating it if absent.
func setRecord(ctx context.Context, ws world.WorldState, key string, value int) error {
	_, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
		bcs.SetBlock(block_mock.NewExample(strconv.Itoa(value)), true)
		return nil
	})
	return err
}

// getRecord reads the record at key, or zero when it is absent.
func getRecord(ctx context.Context, ws world.WorldState, key string) (int, error) {
	obj, found, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		return 0, err
	}
	var value int
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		ex, err := block_mock.UnmarshalExample(ctx, bcs)
		if err == nil {
			value, err = strconv.Atoi(ex.GetMsg())
		}
		return err
	})
	return value, err
}

// getRecordBlock reads the record at key through its block ref: named opens a
// cursor on the ref, and otherwise a cursor opened with no ref moves to it.
func getRecordBlock(ctx context.Context, ws world.WorldState, key string, named bool) (int, error) {
	// Find the record's block.
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return 0, err
	}
	defer world.ReleaseObjectState(obj)
	ref, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return 0, err
	}

	// Decode it.
	var open *bucket.ObjectRef
	if named {
		open = &bucket.ObjectRef{RootRef: ref.GetRootRef()}
	}
	var value int
	_, err = world.AccessObject(ctx, ws.AccessWorldState, open, func(bcs *block.Cursor) error {
		if !named {
			bcs = bcs.Detach(true)
			bcs.ClearAllRefs()
			bcs.SetRefAtCursor(ref.GetRootRef(), true)
		}
		ex, err := block_mock.UnmarshalExample(ctx, bcs)
		if err == nil {
			value, err = strconv.Atoi(ex.GetMsg())
		}
		return err
	})
	return value, err
}

// writeStep is one part of a write.
type writeStep func(context.Context, world.WorldState) error

// TestForkedWriteConflicts opens two remote writes on one World, commits the
// first, and checks whether the second may commit: only if the first changed
// nothing the second read.
func TestForkedWriteConflicts(t *testing.T) {
	// Start an engine that forks remote writes.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer ref.Release()
	ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)

	// Name the steps the cases combine.
	read := func(key string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error {
			_, err := getRecord(ctx, ws, key)
			return err
		}
	}
	list := func(prefix string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error {
			iter := ws.IterateObjects(ctx, prefix, false)
			defer iter.Close()
			for iter.Next() {
			}
			return iter.Err()
		}
	}
	set := func(key string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error { return setRecord(ctx, ws, key, 7) }
	}
	remove := func(key string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error {
			_, err := ws.DeleteObject(ctx, key)
			return err
		}
	}
	quad := func(from, to string) world.GraphQuad {
		var obj string
		if to != "" {
			obj = world.KeyToGraphValue(to).String()
		}
		return world.NewGraphQuad(world.KeyToGraphValue(from).String(), "<link>", obj, "")
	}
	link := func(from, to string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error { return ws.SetGraphQuad(ctx, quad(from, to)) }
	}
	edges := func(from string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error {
			_, err := ws.LookupGraphQuads(ctx, quad(from, ""), 0)
			return err
		}
	}
	apply := func(key string) writeStep {
		return func(ctx context.Context, ws world.WorldState) error {
			_, _, err := ws.ApplyWorldOp(ctx, world_mock.NewMockWorldOp(key, "op"), "")
			return err
		}
	}

	for i, tc := range []struct {
		name                string
		read, first, second writeStep
		conflict            bool
	}{
		{"disjoint", read("a"), set("b"), set("c"), false},
		{"lost update", read("a"), set("a"), set("a"), true},
		{"stale read", read("a"), set("a"), set("c"), true},
		{"blind write", nil, set("a"), set("a"), true},
		{"absent key created", read("new"), set("new"), set("c"), true},
		{"read key deleted", read("d"), remove("d"), set("c"), true},
		{"phantom in prefix", list("p/"), set("p/1"), set("c"), true},
		{"other prefix", list("p/"), set("q/1"), set("c"), false},
		{"phantom edge", edges("a"), link("a", "b"), set("c"), true},
		{"other edge", edges("a"), link("b", "a"), set("c"), false},
		{"link to deleted object", nil, remove("e"), link("a", "e"), true},
		{"disjoint operation", nil, set("b"), apply("a"), false},
		{"operation read changed", nil, set("a"), apply("a"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Restore the records.
			err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
				for n, key := range []string{"a", "b", "c", "d", "e"} {
					if err := setRecord(ctx, ws, key, 100*(i+1)+n); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			// Open both writes before either commits.
			first, err := eng.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Discard()
			second, err := eng.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Discard()
			if tc.read != nil {
				if err := tc.read(ctx, second); err != nil {
					t.Fatal(err)
				}
			}

			// Commit the first, then try the second.
			if err := tc.first(ctx, first); err != nil {
				t.Fatal(err)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := tc.second(ctx, second); err != nil {
				t.Fatal(err)
			}
			err = second.Commit(ctx)
			if tc.conflict != world.IsSuperseded(err) || !tc.conflict && err != nil {
				t.Fatalf("second commit: %v, want conflict %v; forks committed, touched, unlisted, held %v", err, tc.conflict, forkOutcomes(f))
			}
		})
	}
}

// TestForkedWritesSerializable runs remote writers that move units between
// shared records, reading two and writing two, and checks that no unit is made
// or lost. The operations of such a write name the revisions they replace, so
// they refuse most stale commits by themselves. TestForkedWritesSkew checks the
// reads nothing else guards.
func TestForkedWritesSerializable(t *testing.T) {
	// Start an engine that forks remote writes.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer func() { ref.Release() }()
	const records, writers, moves = 16, 16, 12
	createWriterRecords(t, eng, records)

	// Move units, running each refused move again.
	var wg sync.WaitGroup
	var conflicts atomic.Int64
	for w := range writers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(1, uint64(w))) //nolint:gosec
			for range moves {
				from := rng.IntN(records)
				to := (from + 1 + rng.IntN(records-1)) % records
				for {
					// Let half the writers hold the slot after repeated refusals.
					// GoScript does not wait for a call through a variable here.
					ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)
					move := func(ctx context.Context, ws world.WorldState) error {
						return moveUnit(ctx, ws, writerKey(from), writerKey(to))
					}
					var err error
					if w%2 == 1 {
						err = world.ExecTransaction(ctx, eng, true, move)
					} else {
						err = world.ExecTransactionOnce(ctx, eng, true, move)
					}
					if err == nil {
						break
					}
					if !world.IsSuperseded(err) {
						t.Errorf("writer %d: %v", w, err)
						return
					}
					conflicts.Add(1)
				}
			}
		})
	}
	wg.Wait()

	t.Logf("%d moves, %d conflicts, forks committed, touched, unlisted, held %v", writers*moves, conflicts.Load(), forkOutcomes(f))
	if conflicts.Load() == 0 {
		t.Fatal("no writes overlapped, so the test checked nothing")
	}

	// Every move takes one unit from a record and gives one to another, in the
	// World the writers left and in the one a new mount opens.
	before := recordValues(t, eng, records)
	var total int
	for _, value := range before {
		total += value
	}
	if total != 0 {
		t.Fatalf("total %d, want 0: %v", total, before)
	}
	eng, ref = f.remount(t.Context(), t, eng, ref)
	if after := recordValues(t, eng, records); !slices.Equal(before, after) {
		t.Fatalf("remounted records %v, want %v", after, before)
	}
}

// TestForkedWritesSkew runs remote writers that each take a unit from one
// record of a pair while the pair holds any. A take reads both records and
// writes one, so two takes that miss each other both commit and overdraw the
// pair. Only the check of the reads prevents that.
func TestForkedWritesSkew(t *testing.T) {
	// Start an engine that forks remote writes and give each pair its units.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer ref.Release()
	const pairs, units, writers = 4, 20, 16
	createWriterRecords(t, eng, 2*pairs)
	if err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
		for i := range pairs {
			if err := setRecord(ctx, ws, writerKey(2*i), units); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Take from every pair until it is empty, from either of its records.
	before := forkOutcomes(f)
	var wg sync.WaitGroup
	var taken atomic.Int64
	for w := range writers {
		wg.Go(func() {
			for more := true; more; {
				err := world.ExecTransactionOnce(world.WithReruns(world.WithWriterLease(t.Context()), true), eng, true, func(ctx context.Context, ws world.WorldState) error {
					var err error
					more, err = takeUnit(ctx, ws, w%pairs, w/pairs%2)
					return err
				})
				switch {
				case world.IsSuperseded(err):
					more = true
				case err != nil:
					t.Errorf("writer %d: %v", w, err)
					return
				case more:
					taken.Add(1)
				}
			}
		})
	}
	wg.Wait()

	// Each unit was taken once.
	outcomes := forkOutcomes(f)
	touched := outcomes[1] - before[1]
	t.Logf("%d units taken, forks committed, touched, unlisted, held %v", taken.Load(), outcomes)
	values := recordValues(t, eng, 2*pairs)
	for i := range pairs {
		if left := values[2*i] + values[2*i+1]; left != 0 {
			t.Errorf("pair %d holds %d units, want 0", i, left)
		}
	}
	if taken.Load() != pairs*units {
		t.Errorf("%d units taken, want %d", taken.Load(), pairs*units)
	}
	if touched == 0 {
		t.Error("no write overlapped, so the test checked nothing")
	}
}

// TestForkedWriteOverRPC drives the Space through the resource server as a
// plugin does. Its writes run on forks, a
// refused one reaches the client as superseded, and what they wrote outlives a
// remount.
func TestForkedWriteOverRPC(t *testing.T) {
	// Serve an engine that forks remote writes.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer func() { ref.Release() }()
	createWriterRecords(t, eng, 2)
	remote := serveEngine(t, f, eng)

	// Read, list, link, create, replace and delete in one write.
	link := world.NewGraphQuad(world.KeyToGraphValue("made").String(), "<link>", world.KeyToGraphValue(writerKey(0)).String(), "")
	before := forkOutcomes(f)
	if err := world.ExecTransaction(t.Context(), remote, true, func(ctx context.Context, ws world.WorldState) error {
		value, err := getRecord(ctx, ws, writerKey(0))
		if err != nil {
			return err
		}
		iter := ws.IterateObjects(ctx, "writer-", false)
		defer iter.Close()
		for iter.Next() {
			value++
		}
		if err := iter.Err(); err != nil {
			return err
		}
		if err := setRecord(ctx, ws, "made", value); err != nil {
			return err
		}
		if err := ws.SetGraphQuad(ctx, link); err != nil {
			return err
		}
		if quads, err := ws.LookupGraphQuads(ctx, link, 0); err != nil || len(quads) != 1 {
			return fmt.Errorf("the write reads %d of its own quads: %w", len(quads), err)
		}
		if err := setRecord(ctx, ws, writerKey(0), 5); err != nil {
			return err
		}
		_, err = ws.DeleteObject(ctx, writerKey(1))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := forkOutcomes(f); after[0] != before[0]+1 {
		t.Fatalf("forks committed, touched, unlisted, held %v then %v, want one more committed", before, after)
	}

	// Commit a write that checked an immutable value by its block ref, as each
	// GLaDOS write checks its turn's Target, although another write landed
	// meanwhile. The check opens a cursor with no ref, which names nothing.
	reruns := world.WithReruns(t.Context(), true)
	checked, err := remote.NewTransaction(reruns, true)
	if err != nil {
		t.Fatal(err)
	}
	defer checked.Discard()
	for _, named := range []bool{false, true} {
		if value, err := getRecordBlock(t.Context(), checked, writerKey(0), named); err != nil || value != 5 {
			t.Fatalf("the write read %d by ref, want 5: %v", value, err)
		}
	}
	if err := world.ExecTransaction(t.Context(), remote, true, func(ctx context.Context, ws world.WorldState) error {
		return setRecord(ctx, ws, "unrelated", 1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := setRecord(t.Context(), checked, "checked", 6); err != nil {
		t.Fatal(err)
	}
	if err := checked.Commit(t.Context()); err != nil {
		t.Fatalf("an unrelated commit refused a write that read by ref: %v", err)
	}

	// Refuse a write whose read another one changed.
	var writes [2]world.Tx
	for i := range writes {
		tx, err := remote.NewTransaction(reruns, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if _, err := getRecord(t.Context(), tx, "made"); err != nil {
			t.Fatal(err)
		}
		writes[i] = tx
	}
	if err := setRecord(t.Context(), writes[0], "made", 7); err != nil {
		t.Fatal(err)
	}
	if err := setRecord(t.Context(), writes[1], "other", 8); err != nil {
		t.Fatal(err)
	}
	if err := writes[0].Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := writes[1].Commit(t.Context()); !world.IsSuperseded(err) {
		t.Fatalf("a write on a stale read returned %v, want superseded", err)
	}

	// Read the outcome from the operations a new mount replays.
	eng, ref = f.remount(t.Context(), t, eng, ref)
	if err := world.ExecTransaction(t.Context(), eng, false, func(ctx context.Context, ws world.WorldState) error {
		for key, want := range map[string]int{"made": 7, "checked": 6, writerKey(0): 5} {
			if got, err := getRecord(ctx, ws, key); err != nil || got != want {
				t.Errorf("%s holds %d after a remount, want %d: %v", key, got, want, err)
			}
		}
		for _, key := range []string{writerKey(1), "other"} {
			obj, found, err := ws.GetObject(ctx, key)
			world.ReleaseObjectState(obj)
			if err != nil || found {
				t.Errorf("%s exists %v after a remount: %v", key, found, err)
			}
		}
		quads, err := ws.LookupGraphQuads(ctx, link, 0)
		if err == nil && len(quads) != 1 {
			t.Errorf("%d links after a remount, want 1", len(quads))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestForkedCommitWaitEnds commits forks over RPC while another write holds the
// slot. A caller whose deadline passes gets it back at once and wrote nothing,
// also when the deadline is only on the commit's wait, when that passed before
// the commit, and when another client relays the engine. A fork that waits
// longer commits once the slot is free.
func TestForkedCommitWaitEnds(t *testing.T) {
	// Hold the slot of a served engine that forks remote writes.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer ref.Release()
	createWriterRecords(t, eng, 1)
	remote := serveEngine(t, f, eng)
	relayed := serveEngine(t, f, remote)
	holder, err := eng.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Discard()
	fork := func(eng world.Engine, key string) world.Tx {
		t.Helper()
		tx, err := eng.NewTransaction(world.WithReruns(t.Context(), true), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tx.Discard)
		if err := setRecord(t.Context(), tx, key, 1); err != nil {
			t.Fatal(err)
		}
		return tx
	}

	// Let one fork wait for as long as it takes.
	patient := fork(remote, "patient")
	committed := make(chan error, 1)
	go func() { committed <- patient.Commit(t.Context()) }()

	// End the wait of the others while the slot is still held.
	for _, key := range []string{"deadline", "wait", "passed", "relayed"} {
		from := remote
		if key == "relayed" {
			from = relayed
		}
		tx := fork(from, key)
		limit, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		ctx := limit
		if key != "deadline" {
			ctx = world.WithCommitWait(context.WithoutCancel(limit), limit)
		}
		if key == "passed" {
			<-limit.Done()
		}
		returned := make(chan error, 1)
		go func() { returned <- tx.Commit(ctx) }()
		select {
		case err := <-returned:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s: the commit returned %v, want its deadline", key, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the commit outlived its deadline", key)
		}
	}

	// Free the slot, and find only the patient fork's record.
	holder.Discard()
	if err := <-committed; err != nil {
		t.Fatal(err)
	}
	if err := world.ExecTransaction(t.Context(), eng, false, func(ctx context.Context, ws world.WorldState) error {
		for key, want := range map[string]int{"patient": 1, "deadline": 0, "wait": 0, "passed": 0, "relayed": 0} {
			if got, err := getRecord(ctx, ws, key); err != nil || got != want {
				t.Errorf("%s holds %d, %v, want %d", key, got, err, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestWriteThatDoesNotRerunHoldsSlot opens writes over RPC without saying they
// rerun, as the CLI and every client built before the field do, and checks that
// they hold the writer slot and lose to no other write. A client that does say
// so is served the same way by a Space whose switch is off.
func TestWriteThatDoesNotRerunHoldsSlot(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		reruns    bool
		held      uint64
	}{
		{"client does not rerun", "on", false, 1},
		{"switch off", "off", true, 0},
		{"switch on for another space", "another-space", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Serve the Space and open a write that read a record.
			t.Setenv(space_world.ForkedWritesEnv, tc.env)
			f := newAdapterFixture(t)
			eng, ref := f.start(t)
			defer ref.Release()
			createWriterRecords(t, eng, 1)
			remote := serveEngine(t, f, eng)
			before := forkOutcomes(f)
			tx, err := remote.NewTransaction(world.WithReruns(t.Context(), tc.reruns), true)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Discard()
			if _, err := getRecord(t.Context(), tx, writerKey(0)); err != nil {
				t.Fatal(err)
			}

			// Another write waits for it.
			if !slotHeld(t, eng) {
				t.Fatal("another write opened beside one that holds the slot")
			}

			// It commits, although its caller no longer waits for the slot, and
			// only a Space that forks counts it.
			if err := setRecord(t.Context(), tx, writerKey(0), 3); err != nil {
				t.Fatal(err)
			}
			ended, end := context.WithCancel(t.Context())
			end()
			if err := tx.Commit(world.WithCommitWait(t.Context(), ended)); err != nil {
				t.Fatal(err)
			}
			after := forkOutcomes(f)
			if want := [4]uint64{before[0], before[1], before[2], before[3] + tc.held}; after != want {
				t.Fatalf("forks committed, touched, unlisted, held %v, want %v", after, want)
			}
		})
	}
}

// slotHeld reports whether a write of the daemon's own waits for the slot.
func slotHeld(t *testing.T, eng world.Engine) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	tx, err := eng.NewTransaction(ctx, true)
	if err == nil {
		tx.Discard()
		return false
	}
	if ctx.Err() == nil {
		t.Fatal(err)
	}
	return true
}

// TestForkedWriteFinishesAfterLosses makes a remote write lose every forked try
// to a rival and checks that its next try holds the slot and commits.
func TestForkedWriteFinishesAfterLosses(t *testing.T) {
	// Serve an engine that forks remote writes.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer ref.Release()
	createWriterRecords(t, eng, 1)
	remote := serveEngine(t, f, eng)

	// Change the record after each forked try read it.
	const forkedTries = 8
	before := forkOutcomes(f)
	tries := 0
	if err := world.ExecTransaction(t.Context(), remote, true, func(ctx context.Context, ws world.WorldState) error {
		tries++
		value, err := getRecord(ctx, ws, writerKey(0))
		if err != nil {
			return err
		}
		if tries <= forkedTries {
			if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
				return setRecord(ctx, ws, writerKey(0), tries)
			}); err != nil {
				return err
			}
		} else if !slotHeld(t, eng) {
			t.Error("the last try did not hold the slot")
		}
		return setRecord(ctx, ws, writerKey(0), value+100)
	}); err != nil {
		t.Fatal(err)
	}

	// It read the last rival's value and wrote on top of it.
	after := forkOutcomes(f)
	if want := [4]uint64{before[0], before[1] + forkedTries, before[2], before[3] + 1}; tries != forkedTries+1 || after != want {
		t.Fatalf("%d tries, forks committed, touched, unlisted, held %v, want %d tries and %v", tries, after, forkedTries+1, want)
	}
	if values := recordValues(t, eng, 1); values[0] != forkedTries+100 {
		t.Fatalf("record holds %d, want %d", values[0], forkedTries+100)
	}
}

// TestRefusedFirstTryReruns refuses the first try of each write and checks that
// a write reruns once and commits, from the daemon's own code and over RPC,
// with forks off and on.
func TestRefusedFirstTryReruns(t *testing.T) {
	for _, forks := range []string{"off", "on"} {
		t.Run("forks="+forks, func(t *testing.T) {
			// Serve the Space.
			t.Setenv(space_world.ForkedWritesEnv, forks)
			f := newAdapterFixture(t)
			eng, ref := f.start(t)
			defer ref.Release()
			createWriterRecords(t, eng, 1)
			remote := serveEngine(t, f, eng)

			// Count the runs of one write through each engine.
			t.Setenv(world.RefuseFirstTryEnv, "on")
			for i, eng := range []world.Engine{eng, remote} {
				runs := 0
				if err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
					runs++
					return setRecord(ctx, ws, writerKey(0), 10*i+runs)
				}); err != nil {
					t.Fatal(err)
				}
				if value := recordValues(t, eng, 1)[0]; runs != 2 || value != 10*i+2 {
					t.Fatalf("engine %d: %d runs left %d, want 2 runs leaving %d", i, runs, value, 10*i+2)
				}
			}
		})
	}
}

// TestForkedWriteLease leaves a fork idle past the writer lease and checks that
// it ends as superseded and frees the World it held, that a fork in use
// outlives the lease, and that retiring the engine ends an open fork.
func TestForkedWriteLease(t *testing.T) {
	// Start an engine that forks remote writes under a short lease.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	t.Setenv(world.WriterLeaseEnv, "300ms")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	createWriterRecords(t, eng, 2)
	var served *space_world.Engine
	if err := world.AccessEngine(t.Context(), eng, func(_ context.Context, eng world.Engine) error {
		served = eng.(*space_world.Engine)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := world.WithReruns(world.WithWriterLease(t.Context()), true)
	open := func() world.Tx {
		t.Helper()
		tx, err := eng.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}

	// Leave a fork that wrote a record, and move the World past its head.
	quiet := open()
	defer quiet.Discard()
	if err := setRecord(ctx, quiet, writerKey(0), 1); err != nil {
		t.Fatal(err)
	}
	forked, _, err := served.GetHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	holdsFork := func() bool {
		return slices.ContainsFunc(served.ReadRoots(), forked.EqualsRef)
	}
	if err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
		return setRecord(ctx, ws, writerKey(1), 2)
	}); err != nil {
		t.Fatal(err)
	}
	if !holdsFork() {
		t.Fatal("an open fork does not hold the World it started from")
	}

	// It ends at the lease and holds nothing.
	idle, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := served.WaitIdle(idle); err != nil {
		t.Fatalf("the quiet fork never ended: %v", err)
	}
	if holdsFork() {
		t.Fatal("an expired fork still holds the World it started from")
	}
	if err := setRecord(ctx, quiet, writerKey(0), 1); !errors.Is(err, world.ErrWriterLeaseExpired) {
		t.Fatalf("a write after the lease returned %v, want %v", err, world.ErrWriterLeaseExpired)
	}
	if err := quiet.Commit(ctx); !world.IsSuperseded(err) {
		t.Fatalf("a commit after the lease returned %v, want superseded", err)
	}

	// A fork in use for longer than the lease commits.
	busy := open()
	defer busy.Discard()
	if err := busy.AccessWorldState(ctx, nil, func(*bucket_lookup.Cursor) error {
		time.Sleep(900 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := getRecord(ctx, busy, writerKey(0)); err != nil {
		t.Fatalf("the lease ended a fork whose cursor was open: %v", err)
	}
	for range 5 {
		time.Sleep(100 * time.Millisecond)
		if _, err := getRecord(ctx, busy, writerKey(0)); err != nil {
			t.Fatalf("the lease ended a fork in use: %v", err)
		}
	}
	if err := setRecord(ctx, busy, writerKey(0), 4); err != nil {
		t.Fatal(err)
	}
	if err := busy.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Retiring the engine ends an open fork as superseded.
	left := open()
	defer left.Discard()
	if err := setRecord(ctx, left, writerKey(0), 5); err != nil {
		t.Fatal(err)
	}
	f.retire(t.Context(), t, eng, ref)
	if err := served.WaitIdle(idle); err != nil {
		t.Fatalf("the retired engine still has an open write: %v", err)
	}
	if err := setRecord(ctx, left, writerKey(0), 6); !errors.Is(err, world.ErrEngineRetired) {
		t.Fatalf("a write on a retired engine returned %v, want %v, not its lease", err, world.ErrEngineRetired)
	}
	if err := left.Commit(ctx); !world.IsSuperseded(err) {
		t.Fatalf("a commit on a retired engine returned %v, want superseded", err)
	}
}

// TestRefusedForkReturnsPastRefusingWorld refuses a fork over a change that is
// admitted and not yet stored, and checks that the refusal returns only once a
// new fork reads that change. A fork opened before then would lose to it again.
func TestRefusedForkReturnsPastRefusingWorld(t *testing.T) {
	// Start an engine whose store takes a while to flush.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixtureOn(t, fixtureOpts{dev: device.NewMemory(), frees: true, flushDelay: 200 * time.Millisecond})
	eng, ref := f.start(t)
	defer ref.Release()
	createWriterRecords(t, eng, 1)
	leased := world.WithWriterLease(t.Context())
	forked := world.WithReruns(leased, true)

	// Fork a write that reads and sets the record.
	loser, err := eng.NewTransaction(forked, true)
	if err != nil {
		t.Fatal(err)
	}
	defer loser.Discard()
	if _, err := getRecord(forked, loser, writerKey(0)); err != nil {
		t.Fatal(err)
	}
	if err := setRecord(forked, loser, writerKey(0), 1); err != nil {
		t.Fatal(err)
	}

	// Hold the writer slot with a write to the same record, so the fork's
	// commit meets it admitted.
	winner, err := eng.NewTransaction(leased, true)
	if err != nil {
		t.Fatal(err)
	}
	defer winner.Discard()
	if err := setRecord(leased, winner, writerKey(0), 2); err != nil {
		t.Fatal(err)
	}
	won := make(chan error, 1)
	go func() { won <- winner.Commit(leased) }()

	// The refused fork's rerun reads the winner's value.
	if err := loser.Commit(forked); !world.IsSuperseded(err) {
		t.Fatalf("the losing fork's commit returned %v, want superseded", err)
	}
	rerun, err := eng.NewTransaction(forked, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rerun.Discard()
	if got, err := getRecord(forked, rerun, writerKey(0)); err != nil || got != 2 {
		t.Fatalf("the rerun read %d, %v, want the winner's 2", got, err)
	}
	if err := <-won; err != nil {
		t.Fatal(err)
	}
}

// TestForkedWriteSwitchesChangelog turns a Space's changelog off and on through
// its settings operation, which asks the World it is applied to for more than a
// WorldState has, and checks that a forked write does what a held one does.
func TestForkedWriteSwitchesChangelog(t *testing.T) {
	for _, forks := range []string{"off", "on"} {
		t.Run("forks="+forks, func(t *testing.T) {
			// Start a Space and read its changelog setting from the World root.
			t.Setenv(space_world.ForkedWritesEnv, forks)
			f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
			eng, ref := f.start(t)
			defer func() { ref.Release() }()
			changelog := func() bool {
				t.Helper()
				var enabled bool
				if err := eng.AccessWorldState(t.Context(), nil, func(cursor *bucket_lookup.Cursor) error {
					_, bcs := cursor.BuildTransaction(nil)
					root, err := world_block.UnmarshalWorld(t.Context(), bcs)
					enabled = !root.GetLastChangeDisable()
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return enabled
			}

			// Each setting holds after the write, and in the World a new mount
			// replays.
			before := forkOutcomes(f)[0]
			for _, enabled := range []bool{false, true} {
				if err := world.ExecTransaction(world.WithWriterLease(t.Context()), eng, true, func(ctx context.Context, ws world.WorldState) error {
					_, _, err := space_world_ops.SetSpaceSettings(ctx, ws, "", "", &space_world.SpaceSettings{ChangelogEnabled: enabled}, true, time.Now())
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if got := changelog(); got != enabled {
					t.Fatalf("the changelog is %v after the write set it to %v", got, enabled)
				}
				eng, ref = f.remount(t.Context(), t, eng, ref)
				if got := changelog(); got != enabled {
					t.Fatalf("the changelog is %v after a remount, want %v", got, enabled)
				}
			}

			// Both writes ran on forks exactly when the switch is on.
			want := map[string]uint64{"off": 0, "on": 2}[forks]
			if got := forkOutcomes(f)[0] - before; got != want {
				t.Fatalf("%d writes committed from forks, want %d", got, want)
			}
		})
	}
}

// TestForkedWriteDeletesGraphObject deletes an object's links in a forked write
// and checks that the World and a new mount's replay both lose them.
func TestForkedWriteDeletesGraphObject(t *testing.T) {
	// Link three records to and from the first, and to one another.
	t.Setenv(space_world.ForkedWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer func() { ref.Release() }()
	createWriterRecords(t, eng, 3)
	key := func(i int) string { return world.KeyToGraphValue(writerKey(i)).String() }
	if err := world.ExecTransaction(t.Context(), eng, true, func(ctx context.Context, ws world.WorldState) error {
		for _, link := range [][2]int{{0, 0}, {0, 1}, {2, 0}, {1, 2}} {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuad(key(link[0]), "<link>", key(link[1]), "")); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Delete the first record's links from a fork.
	before := forkOutcomes(f)
	if err := world.ExecTransaction(world.WithWriterLease(t.Context()), eng, true, func(ctx context.Context, ws world.WorldState) error {
		return ws.DeleteGraphObject(ctx, writerKey(0))
	}); err != nil {
		t.Fatal(err)
	}
	if after := forkOutcomes(f); after[0] != before[0]+1 {
		t.Fatalf("forks committed, touched, unlisted, held %v then %v, want one more committed", before, after)
	}

	// Only the link between the others is left, before and after a remount.
	check := func(when string) {
		t.Helper()
		if err := world.ExecTransaction(t.Context(), eng, false, func(ctx context.Context, ws world.WorldState) error {
			quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "<link>", "", ""), 0)
			if err == nil && (len(quads) != 1 || quads[0].GetSubject() != key(1)) {
				t.Errorf("%s: links %v, want only the one from %s", when, quads, key(1))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check("after the commit")
	eng, ref = f.remount(t.Context(), t, eng, ref)
	check("after a remount")
}

// serveEngine serves eng through a resource server over a pipe and returns the
// SDK engine a plugin would use.
func serveEngine(t *testing.T, f *adapterFixture, eng world.Engine) world.Engine {
	t.Helper()
	clientPipe, serverPipe := net.Pipe()

	// Serve the engine as the root resource.
	mount := resource_world.NewMount(f.tb.Logger, f.tb.Bus, nil).NewEngineResource(eng, &s4wave_world.EngineInfo{EngineId: f.engineID})
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(mount.GetMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	serverConn, err := srpc.NewMuxedConn(serverPipe, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var served sync.WaitGroup
	served.Go(func() { _ = srpc.NewServer(mux).AcceptMuxedConn(t.Context(), serverConn) })

	// Connect the client, and close both ends before the test's engine.
	clientConn, err := srpc.NewMuxedConn(clientPipe, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(t.Context(), resource.NewSRPCResourceServiceClient(srpc.NewClientWithMuxedConn(clientConn)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		client.Release()
		_ = clientPipe.Close()
		_ = serverPipe.Close()
		served.Wait()
	})
	remote, err := sdk_world_engine.NewSDKEngine(client, client.AccessRootResource())
	if err != nil {
		t.Fatal(err)
	}
	return remote
}

// takeUnit takes a unit from the side record of a pair if the pair holds any,
// and reports whether it did.
func takeUnit(ctx context.Context, ws world.WorldState, pair, side int) (bool, error) {
	var values [2]int
	for i := range values {
		var err error
		if values[i], err = getRecord(ctx, ws, writerKey(2*pair+i)); err != nil {
			return false, err
		}
	}
	if values[0]+values[1] <= 0 {
		return false, nil
	}
	time.Sleep(time.Millisecond)
	return true, setRecord(ctx, ws, writerKey(2*pair+side), values[side]-1)
}

// recordValues reads the first n records in one transaction.
func recordValues(t *testing.T, eng world.Engine, n int) []int {
	t.Helper()
	values := make([]int, n)
	if err := world.ExecTransaction(t.Context(), eng, false, func(ctx context.Context, ws world.WorldState) error {
		for i := range values {
			var err error
			if values[i], err = getRecord(ctx, ws, writerKey(i)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return values
}

// moveUnit moves one unit between two records, pausing between its reads and
// its writes so concurrent moves overlap.
func moveUnit(ctx context.Context, ws world.WorldState, from, to string) error {
	a, err := getRecord(ctx, ws, from)
	if err != nil {
		return err
	}
	b, err := getRecord(ctx, ws, to)
	if err != nil {
		return err
	}
	time.Sleep(time.Millisecond)
	if err := setRecord(ctx, ws, from, a-1); err != nil {
		return err
	}
	return setRecord(ctx, ws, to, b+1)
}
