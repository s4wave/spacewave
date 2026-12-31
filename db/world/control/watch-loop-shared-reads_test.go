package world_control_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestWatchLoopSharedReads runs a loop whose handler reads nothing itself, and
// adds what the value it uses was read from. Only that wakes the loop.
func TestWatchLoopSharedReads(t *testing.T) {
	// Open the World testbed.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ws := tb.WorldState

	// Read an object once for every loop.
	reads := world.NewReadSet()
	if _, err := reads.Track(ws).HasObject(ctx, "shared"); err != nil {
		t.Fatal(err)
	}
	runs := make(chan struct{}, 4)
	loop := world_control.NewWatchLoop(tb.Logger, "", world_control.NewWaitForStateHandler(func(
		ctx context.Context, _ world.WorldState, _ world.ObjectState, _ *block.Cursor, _ uint64,
	) (bool, error) {
		world.AddViewReads(ctx, reads, time.Time{})
		runs <- struct{}{}
		return true, nil
	}))
	go func() { _ = loop.Execute(ctx, ws) }()
	recvWatchLoopValue(t, runs, "first run")

	// Create another object, then the one that was read.
	for _, key := range []string{"other", "shared"} {
		obj, err := ws.CreateObject(ctx, key, nil)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if key == "shared" {
			recvWatchLoopValue(t, runs, "run after the read object changed")
			continue
		}
		select {
		case <-runs:
			t.Fatal("an unrelated change ran the handler")
		case <-time.After(200 * time.Millisecond):
		}
	}
}
