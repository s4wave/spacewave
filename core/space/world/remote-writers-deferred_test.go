package space_world_test

import (
	"bytes"
	"context"
	"crypto/rand"
	mrand "math/rand/v2"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// TestForkedWriteDeferredDrained writes a blob larger than a fork's buffer, so
// the fork drains most of it to its own stage and only that stage holds those
// blocks. One collection runs before the commit holds them. The commit stops
// waiting before any move it left queued lands, which ends the fork, and another
// collection frees what nothing holds. The write must apply and read back whole.
func TestForkedWriteDeferredDrained(t *testing.T) {
	// Start an engine that forks remote writes and defers their root moves.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	t.Setenv(space_world.DeferredRootMoveEnv, "on")
	ctx = forkWrites(ctx, t)
	f := newAdapterFixtureOn(t, fixtureOpts{frees: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()
	held := forkOutcomes(f)[3]
	if err := adapterOf(ctx, t, eng).WaitCursorSaved(ctx); err != nil {
		t.Fatalf("the first replay cursor save did not land: %v", err)
	}

	// Collect while the drained candidate holds no root yet, and stop any
	// queued move.
	var drained atomic.Bool
	collector := f.volume.(volume.Collector)
	defer space_world.SetAdmittedHook(func(c world.Candidate) {
		if !c.Staged {
			return
		}
		drained.Store(true)
		for more := true; more; {
			res, err := collector.Collect(ctx)
			if err != nil {
				t.Errorf("collect before the hold: %v", err)
				return
			}
			more = res.More
		}
	})()
	reached, resume := pauseFirstLanding(t)

	// Write the blob. The wait for a stopped move ends at the deadline, and a
	// write whose moves landed in its turn may return stored.
	t.Setenv(world_block.DurabilityTimeoutEnv, "2s")
	data := make([]byte, 80<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := writeBlob(ctx, eng, "drained", data); err != nil && !errors.Is(err, world.ErrDurabilityUnknown) {
		t.Fatal(err)
	}

	// Free what nothing holds, then let a stopped move land.
	collectDecoy(ctx, t, f)
	resume()
	select {
	case <-reached:
		t.Log("the write left a root move queued past its turn")
	default:
	}
	if !drained.Load() {
		t.Error("no candidate reported the blocks its fork drained")
	}

	// The write must apply and survive another collection and a remount.
	t.Setenv(world_block.DurabilityTimeoutEnv, "30s")
	if err := writeBlob(ctx, eng, "after", []byte("after")); err != nil {
		t.Fatal(err)
	}
	collectDecoy(ctx, t, f)
	eng, engRef = f.remount(ctx, t, eng, engRef)
	got, found, err := readBlob(ctx, eng, "drained")
	if err != nil || !found || !bytes.Equal(got, data) {
		t.Fatalf("the drained blob read %d bytes, found %v, %v, want %d; %s", len(got), found, err, len(data), f.collectReport(ctx))
	}
	if held = forkOutcomes(f)[3] - held; held != 0 {
		t.Fatalf("%d writes held the slot, want every write on a fork", held)
	}
}

// TestForkedWritesPowerCut cuts power at random device calls under concurrent
// forked writers whose root moves are deferred, while the collector runs. After
// each cut it boots, frees what no durable hold keeps, and requires every root
// a stored operation names, every write that returned without an error, and
// every blob that read back after an earlier cut. It runs with one state write
// for each operation and with one for each group that waits.
func TestForkedWritesPowerCut(t *testing.T) {
	for _, grouped := range []string{"off", "on"} {
		t.Run("grouped="+grouped, func(t *testing.T) { testForkedWritesPowerCut(t, grouped) })
	}
}

// testForkedWritesPowerCut is TestForkedWritesPowerCut with grouped writes set
// to grouped.
func testForkedWritesPowerCut(t *testing.T, grouped string) {
	// Start an engine on a device that can lose power.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	t.Setenv(space_world.DeferredRootMoveEnv, "on")
	t.Setenv(space_world.GroupedWritesEnv, grouped)
	ctx = forkWrites(ctx, t)
	lookup := optypes.LookupWorldOp
	dev := device.NewMemory()
	f := newAdapterFixtureOn(t, fixtureOpts{dev: dev, frees: true, opTypes: &space_world.OpTypes{Lookup: lookup}})
	eng, engRef := f.start(t)
	defer func() { engRef.Release() }()

	// Note the writes that queued their hold.
	var queued atomic.Int64
	defer space_world.SetLandHook(func(q bool) error {
		if q {
			queued.Add(1)
		}
		return nil
	})()

	// Each reboot copies the device image and checks every surviving blob.
	// Keep the full checks on a shorter history under GoScript and race.
	const writers = 6
	cuts := 24
	if runtime.GOOS == "js" || raceEnabled {
		cuts = 8
	}
	rng := mrand.New(mrand.NewPCG(7, 0)) //nolint:gosec
	var mtx sync.Mutex
	blobs, durable := make(map[string][]byte), make(map[string]bool)
	acked, lost := 0, 0
	for cut := range cuts {
		// Write and collect until the power goes.
		wctx, stop := context.WithTimeout(ctx, 20*time.Second)
		collector := f.volume.(volume.Collector)
		var wg sync.WaitGroup
		var passes atomic.Int64
		dev.CrashAfter(20 + rng.IntN(200))
		for w := range writers {
			wg.Go(func() {
				for n := 0; wctx.Err() == nil; n++ {
					data := make([]byte, 64<<10)
					if _, err := rand.Read(data); err != nil {
						t.Error(err)
						return
					}
					k := strconv.Itoa(cut) + "-" + strconv.Itoa(w) + "-" + strconv.Itoa(n)
					mtx.Lock()
					blobs[k] = data
					mtx.Unlock()
					if err := writeBlob(wctx, eng, k, data); err != nil {
						continue
					}
					mtx.Lock()
					durable[k] = true
					acked++
					mtx.Unlock()
				}
			})
		}
		wg.Go(func() {
			for wctx.Err() == nil {
				if _, err := collector.Collect(wctx); err != nil {
					return
				}
				passes.Add(1)
			}
		})
		select {
		case <-f.bootDev.cut:
		case <-wctx.Done():
			t.Fatalf("cut %d: the writers made too few device calls to reach it", cut)
		}

		// An admitted write ignores request cancellation. Stop the crashed
		// engine before joining writers so they need not wait for its
		// durability deadline when it can no longer report a decision.
		stop()
		engRef.Stop()
		wg.Wait()

		// Boot, free what no durable hold keeps, and read every blob.
		f.powerCut(t, uint64(cut))
		f.collect(t)
		requireDurableSetRoots(ctx, t, f.space(t), lookup)
		eng, engRef = f.start(t)
		for k, data := range blobs {
			got, found, err := readBlob(ctx, eng, k)
			switch {
			case err != nil:
				t.Fatalf("cut %d: blob %s: %v; %s", cut, k, err, f.collectReport(ctx))
			case !found && durable[k]:
				t.Fatalf("cut %d: durable blob %s is gone", cut, k)
			case !found:
				lost++
				delete(blobs, k)
			case !bytes.Equal(got, data):
				t.Fatalf("cut %d: blob %s read %d bytes, want %d", cut, k, len(got), len(data))
			default:
				durable[k] = true
			}
		}
		if passes.Load() == 0 {
			t.Logf("cut %d: no collection finished before the cut", cut)
		}
	}

	// Require that the cuts met queued moves and lost writes.
	t.Logf("%d cuts: %d writes returned stored, %d were lost unreported, %d queued a root move", cuts, acked, lost, queued.Load())
	if acked == 0 || lost == 0 || queued.Load() == 0 {
		t.Fatal("the cuts met no stored write, no lost write or no queued root move, so the test checked nothing")
	}
}

// TestDeferredMovesPerSpace opens a Space under each value of the switch and
// checks whether its writes queue their root moves.
func TestDeferredMovesPerSpace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value func(id string) string
		want  bool
	}{
		{"on", func(string) string { return "on" }, true},
		{"listed", func(id string) string { return "another-space, " + id }, true},
		{"not listed", func(string) string { return "another-space" }, false},
		{"off", func(string) string { return "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Open the Space under the switch.
			f := newAdapterFixtureOn(t, fixtureOpts{opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}})
			t.Setenv(space_world.DeferredRootMoveEnv, tc.value(f.ref.GetProviderResourceRef().GetId()))
			eng, ref := f.start(t)
			defer ref.Release()

			// Write a payload and note whether its hold was queued.
			var queued atomic.Bool
			defer space_world.SetLandHook(func(q bool) error {
				if q {
					queued.Store(true)
				}
				return nil
			})()
			if err := writeBlob(t.Context(), eng, "blob", []byte("payload")); err != nil {
				t.Fatal(err)
			}
			if queued.Load() != tc.want {
				t.Fatalf("queued root moves %v, want %v", queued.Load(), tc.want)
			}
		})
	}
}
