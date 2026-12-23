package space_world_test

import (
	"context"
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
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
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
// writes waiting operations in groups, or also moves held roots in the durable
// step.
var writerModes = []struct{ name, fork, group, deferred string }{
	{"slot", "off", "off", "off"},
	{"fork", "on", "off", "off"},
	{"fork+group", "on", "on", "off"},
	{"fork+group+defer", "on", "on", "on"},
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
			t.Setenv(world_block.OptimisticWritesEnv, mode.fork)
			t.Setenv(space_world.GroupCommitEnv, mode.group)
			t.Setenv(space_world.DeferredRootMoveEnv, mode.deferred)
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
				before := forkOutcomes(t, eng)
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
				after := forkOutcomes(t, eng)
				t.Logf("mode=%-16s writers=%-3d records=%-3d hot=%-2d writes=%-5d %7.1f writes/s  p50=%-8s p99=%-8s gave-up=%d forks committed=%d touched=%d unproven=%d long=%d max=%s",
					mode.name, c.writers, c.records, c.hot, len(took), float64(len(took))/elapsed.Seconds(),
					took[len(took)/2].Round(100*time.Microsecond), took[len(took)*99/100].Round(100*time.Microsecond), gaveUp.Load(),
					after[0]-before[0], after[1]-before[1], after[2]-before[2], len(tookLong), longest.Round(time.Millisecond))
			}
		})
	}
}

// forkOutcomes returns how many of the engine's optimistic writes committed,
// were refused for a changed read, and were refused without evidence.
func forkOutcomes(t *testing.T, eng world.Engine) [3]uint64 {
	t.Helper()
	var out [3]uint64
	if err := world.AccessEngine(t.Context(), eng, func(_ context.Context, eng world.Engine) error {
		stats := eng.(*space_world.Engine).OptimisticStats()
		out = [3]uint64{stats.Committed.Load(), stats.Touched.Load(), stats.Unproven.Load()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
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
	t.Setenv(world_block.OptimisticWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer ref.Release()
	ctx := world.WithWriterLease(t.Context())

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
				t.Fatalf("second commit: %v, want conflict %v; forks committed, touched, unproven %v", err, tc.conflict, forkOutcomes(t, eng))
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
	for _, group := range []string{"off", "on"} {
		t.Run("group="+group, func(t *testing.T) { testForkedWritesSerializable(t, group) })
	}
}

// testForkedWritesSerializable runs the check with group commit set to group,
// then again on what a remounted engine replays.
func testForkedWritesSerializable(t *testing.T, group string) {
	// Start an engine that forks remote writes.
	t.Setenv(world_block.OptimisticWritesEnv, "on")
	t.Setenv(space_world.GroupCommitEnv, group)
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
			// Let half the writers hold the slot after repeated refusals.
			exec := world.ExecTransactionOnce
			if w%2 == 1 {
				exec = world.ExecTransaction
			}
			rng := rand.New(rand.NewPCG(1, uint64(w))) //nolint:gosec
			for range moves {
				from := rng.IntN(records)
				to := (from + 1 + rng.IntN(records-1)) % records
				for {
					err := exec(world.WithWriterLease(t.Context()), eng, true, func(ctx context.Context, ws world.WorldState) error {
						return moveUnit(ctx, ws, writerKey(from), writerKey(to))
					})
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

	t.Logf("%d moves, %d conflicts, forks committed, touched, unproven %v", writers*moves, conflicts.Load(), forkOutcomes(t, eng))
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
	t.Setenv(world_block.OptimisticWritesEnv, "on")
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
	var wg sync.WaitGroup
	var taken atomic.Int64
	for w := range writers {
		wg.Go(func() {
			for more := true; more; {
				err := world.ExecTransactionOnce(world.WithWriterLease(t.Context()), eng, true, func(ctx context.Context, ws world.WorldState) error {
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
	outcomes := forkOutcomes(t, eng)
	t.Logf("%d units taken, forks committed, touched, unproven %v", taken.Load(), outcomes)
	values := recordValues(t, eng, 2*pairs)
	for i := range pairs {
		if left := values[2*i] + values[2*i+1]; left != 0 {
			t.Errorf("pair %d holds %d units, want 0", i, left)
		}
	}
	if taken.Load() != pairs*units {
		t.Errorf("%d units taken, want %d", taken.Load(), pairs*units)
	}
	if outcomes[1] == 0 {
		t.Error("no write overlapped, so the test checked nothing")
	}
}

// TestForkedWriteOverRPC drives the Space through the resource server as a
// plugin does, with the unchanged SDK client. Its writes run on forks, a
// refused one reaches the client as superseded, and what they wrote outlives a
// remount.
func TestForkedWriteOverRPC(t *testing.T) {
	// Serve an engine that forks remote writes.
	t.Setenv(world_block.OptimisticWritesEnv, "on")
	f := newAdapterFixture(t)
	eng, ref := f.start(t)
	defer func() { ref.Release() }()
	createWriterRecords(t, eng, 2)
	remote := serveEngine(t, f, eng)

	// Read, list, link, create, replace and delete in one write.
	link := world.NewGraphQuad(world.KeyToGraphValue("made").String(), "<link>", world.KeyToGraphValue(writerKey(0)).String(), "")
	before := forkOutcomes(t, eng)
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
	if after := forkOutcomes(t, eng); after[0] != before[0]+1 {
		t.Fatalf("forks committed, touched, unproven %v then %v, want one more committed", before, after)
	}

	// Commit a write that checked an immutable value by its block ref, as each
	// GLaDOS write checks its turn's Target, although another write landed
	// meanwhile. The check opens a cursor with no ref, which names nothing.
	checked, err := remote.NewTransaction(t.Context(), true)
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
		tx, err := remote.NewTransaction(t.Context(), true)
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
