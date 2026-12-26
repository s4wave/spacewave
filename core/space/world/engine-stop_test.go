package space_world_test

import (
	"context"
	"math"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/volume/device"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
)

// createObjects creates each key in a transaction of its own.
func createObjects(ctx context.Context, t *testing.T, eng world.Engine, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			obj, err := ws.CreateObject(ctx, key, nil)
			world.ReleaseObjectState(obj)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// replayStart waits until eng's replay caught up and returns how many
// operations it adopted and ran.
func replayStart(ctx context.Context, t *testing.T, eng world.Engine) (adopted, ran int) {
	t.Helper()
	adopted, ran, err := adapterOf(ctx, t, eng).WaitReplayStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return adopted, ran
}

// TestStopSavesPosition stops a Space World 1 and 30 operations after its last
// save and starts it again. Stop returns once the engine retired, and the next
// run adopts every operation. With the switch off it runs them again.
func TestStopSavesPosition(t *testing.T) {
	for _, n := range []int{1, 30} {
		for _, value := range []string{"on", "off"} {
			t.Run(strconv.Itoa(n)+" operations, switch "+value, func(t *testing.T) {
				// Write n objects, too few for a checkpoint.
				t.Setenv(space_world.ClosingCursorEnv, value)
				ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
				defer cancel()
				f := newAdapterFixtureOn(t, fixtureOpts{countOnly: true})
				eng, ref := f.start(t)
				if err := adapterOf(ctx, t, eng).WaitCursorSaved(ctx); err != nil {
					t.Fatal(err)
				}
				keys := make([]string, n)
				for i := range keys {
					keys[i] = "object-" + strconv.Itoa(i)
				}
				createObjects(ctx, t, eng, keys...)

				// Stop, which returns after the engine retired.
				var served *space_world.Engine
				if err := world.AccessEngine(ctx, eng, func(_ context.Context, eng world.Engine) error {
					served = eng.(*space_world.Engine)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				ref.Stop()
				ended, end := context.WithTimeout(ctx, time.Second)
				defer end()
				if _, err := served.WaitSeqno(ended, math.MaxUint64); !world.IsSuperseded(err) {
					t.Fatalf("the engine still serves after Stop: %v", err)
				}

				// Start again and count what the replay ran.
				eng, ref = f.start(t)
				defer ref.Release()
				adopted, ran := replayStart(ctx, t, eng)
				if value == "on" && (ran != 0 || adopted < n) || value == "off" && ran != n {
					t.Fatalf("the replay adopted %d operations and ran %d of %d", adopted, ran, n)
				}
				if err := hasObjects(ctx, eng, keys...); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// TestStopSurvivesLoss ends a process on a device after Stop and without it,
// with and without a power loss, over several rounds of writes. Each start
// holds every object committed before and accepts new ones. After Stop it runs
// no operation again, even when the power went before the Volume closed.
func TestStopSurvivesLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stop ends the engine before the process.
		stop bool
		// loss cuts the power as the process ends.
		loss bool
	}{
		{"stop, then exit", true, false},
		{"stop, then power loss", true, true},
		{"exit without a stop", false, false},
		{"power loss without a stop", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Start on a device that can lose power.
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			f := newAdapterFixtureOn(t, fixtureOpts{dev: device.NewMemory(), frees: true, countOnly: true})
			var keys []string
			for round := range 4 {
				// Hold every object of the earlier rounds.
				eng, ref := f.start(t)
				_, ran := replayStart(ctx, t, eng)
				if tc.stop && ran != 0 {
					t.Fatalf("round %d ran %d operations again", round, ran)
				}
				if err := hasObjects(ctx, eng, keys...); err != nil {
					t.Fatalf("round %d: %v", round, err)
				}

				// Write more.
				next := []string{"a" + strconv.Itoa(round), "b" + strconv.Itoa(round), "c" + strconv.Itoa(round)}
				createObjects(ctx, t, eng, next...)
				keys = append(keys, next...)

				// End the process, and start it again on the same device.
				if tc.stop {
					ref.Stop()
				}
				if tc.loss {
					f.powerCut(t, uint64(round)) //nolint:gosec // a small round number.
				} else {
					f.halt()
					f.boot(t)
				}
				f.collect(t)
			}
		})
	}
}

// TestStartOnOlderBuildAdoptsPosition stops a World after an operation of a type
// the next build does not declare. That build adopts the saved position instead
// of waiting for a handler, serves the World with the operation's effect, and
// accepts writes. The newer build then continues from them.
func TestStartOnOlderBuildAdoptsPosition(t *testing.T) {
	// Resolve the operation only on the newer build.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var older atomic.Bool
	f := newAdapterFixtureOn(t, fixtureOpts{countOnly: true, opTypes: &space_world.OpTypes{
		Lookup: func(ctx context.Context, opTypeID string) (world.Operation, error) {
			if older.Load() {
				return nil, nil
			}
			return world_mock.LookupMockOp(ctx, opTypeID)
		},
	}})

	// Apply it and stop.
	eng, ref := f.start(t)
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "newer", nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, _, err = ws.ApplyWorldOp(ctx, world_mock.NewMockWorldOp("newer", "hello"), "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ref.Stop()

	// Serve and write on the older build, then on the newer one again.
	want := []string{"newer"}
	for _, step := range []struct {
		older bool
		key   string
	}{{true, "written by the older build"}, {false, "written by the newer build"}} {
		older.Store(step.older)
		eng, ref = f.start(t)
		if adopted, ran := replayStart(ctx, t, eng); ran != 0 || adopted == 0 {
			t.Fatalf("older %v: the replay adopted %d operations and ran %d", step.older, adopted, ran)
		}
		createObjects(ctx, t, eng, step.key)
		want = append(want, step.key)
		if err := hasObjects(ctx, eng, want...); err != nil {
			t.Fatal(err)
		}
		ref.Stop()
	}
}
