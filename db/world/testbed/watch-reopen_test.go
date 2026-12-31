//go:build !js

package testbed

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
)

// openWorldFile opens the World in the database file at path. It collects
// nothing in the background, so every write counted belongs to the test.
func openWorldFile(t *testing.T, path string) *Testbed {
	t.Helper()
	tb, err := WithTestbedOptions(t.Context(), []hydra_testbed.Option{hydra_testbed.WithVolumeConfig(&volume_s4db.Config{
		Path:         path,
		VolumeConfig: &volume_controller.Config{GcIntervalDur: "0s"},
	})}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	return tb
}

// watchedWork counts what the watchers of a World did.
type watchedWork struct {
	// scans receives the block reads of each run of a view that lists the
	// World.
	scans chan uint64
	// wakes receives the seqno of each change a resumed watch reported.
	wakes chan uint64
}

// watchWork starts a view that lists the World and a watch resumed after seqno.
func watchWork(t *testing.T, engine world.Engine, seqno uint64) *watchedWork {
	// List every object on each run of the view.
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w := &watchedWork{scans: make(chan uint64, 64), wakes: make(chan uint64, 64)}
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		_ = world.WatchView(ctx, engine, func(ctx context.Context, ws world.WorldState) error {
			ctx, counter := block.WithReadCounter(ctx)
			it := ws.IterateObjects(ctx, "", false)
			defer it.Close()
			for it.Next() {
			}
			w.scans <- counter.Snapshot().BlockReadCount
			return it.Err()
		})
	}()

	// Report every change after the seqno.
	go func() {
		defer func() { done <- struct{}{} }()
		_ = world.WatchChanges(ctx, engine, seqno, func(seqno uint64, _ *world.ChangeSet) error {
			w.wakes <- seqno
			return nil
		})
	}()
	t.Cleanup(func() { cancel(); <-done; <-done })
	return w
}

// settle waits for the given numbers of scans and wakes, then a moment more. It
// returns the scans since the last call, the blocks they read, and the wakes.
func (w *watchedWork) settle(t *testing.T, wantScans, wantWakes int) (scans int, blocks uint64, wakes int) {
	// Give expected work long enough on a busy machine.
	t.Helper()
	quiet := 150 * time.Millisecond
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	if scans >= wantScans && wakes >= wantWakes {
		timer.Reset(quiet)
	}

	// Count until nothing more comes.
	for {
		select {
		case read := <-w.scans:
			scans++
			blocks += read
		case <-w.wakes:
			wakes++
		case <-timer.C:
			return scans, blocks, wakes
		}
		if scans >= wantScans && wakes >= wantWakes {
			timer.Reset(quiet)
		}
	}
}

// TestWatchReopenedHead reopens a World at the head it was closed at and
// repeats writes that change nothing. Neither may write a new head, run a view
// again or wake a watch resumed from that head. The first real change then runs
// the view once and wakes the watch once.
func TestWatchReopenedHead(t *testing.T) {
	// Commit linked objects and close the World.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "world")
	tb := openWorldFile(t, path)
	ref := &bucket.ObjectRef{BucketId: "bucket"}
	quad := world.NewGraphQuadWithKeys("a", "<p>", "b", "")
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		for _, key := range []string{"a", "b"} {
			obj, err := ws.CreateObject(ctx, key, ref)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		}
		return ws.SetGraphQuad(ctx, quad)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tb.Engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	head, err := tb.Engine.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tb.Release()

	// Resume at the same head.
	tb = openWorldFile(t, path)
	db := volume_s4db.GetDB(tb.Volume)
	seqno, err := tb.Engine.GetSeqno(ctx)
	if err != nil || seqno != head {
		t.Fatalf("reopened at seqno %d, %v, want %d", seqno, err, head)
	}
	commits := db.Seq()
	work := watchWork(t, tb.Engine, head)
	expect := func(when string, wantScans, wantWakes int, maxCommits uint64) {
		t.Helper()
		scans, blocks, wakes := work.settle(t, wantScans, wantWakes)
		got, err := tb.Engine.GetSeqno(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d database commits, %d scans of %d blocks, %d wakes, seqno %d", when, db.Seq()-commits, scans, blocks, wakes, got)
		if scans != wantScans || wakes != wantWakes || db.Seq()-commits > maxCommits {
			t.Errorf("%s: want at most %d database commits, %d scans, %d wakes", when, maxCommits, wantScans, wantWakes)
		}
		commits = db.Seq()
	}
	expect("reopen", 1, 0, 0)

	// Repeat what the World already holds.
	for name, write := range map[string]func(ws world.WorldState) error{
		"empty transaction": func(world.WorldState) error { return nil },
		"same object root": func(ws world.WorldState) error {
			obj, _, err := ws.GetObject(ctx, "a")
			defer world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			_, err = obj.SetRootRef(ctx, ref, world.ObjectSetExpectation(nil))
			return err
		},
		"same link": func(ws world.WorldState) error { return ws.SetGraphQuad(ctx, quad) },
	} {
		if err := world.ExecTransaction(ctx, tb.Engine, true, func(_ context.Context, ws world.WorldState) error {
			return write(ws)
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		expect(name, 0, 0, 0)
	}

	// Change the World.
	ws := world.NewEngineWorldState(tb.Engine, true)
	obj, err := ws.CreateObject(ctx, "c", ref)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	expect("one new object", 1, 1, 8)
}
