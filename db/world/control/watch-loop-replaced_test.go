package world_control_test

import (
	"context"
	"testing"
	"time"

	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/sirupsen/logrus"
)

// TestWatchLoopReplacedWorld replaces the World by another at the same seqno,
// while the handler runs and while the loop waits. Each time the handler must
// run once more and be told to derive everything again, and never be told that
// nothing changed.
func TestWatchLoopReplacedWorld(t *testing.T) {
	// Commit two Worlds with one seqno.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	cursor := bucket_lookup.NewCursor(ctx, nil, le, nil, block_mock.NewMockStore(0), nil, nil, nil, nil)
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	ws := world.NewEngineWorldState(engine, true)
	install := func(ref *bucket.ObjectRef) {
		t.Helper()
		if err := engine.SetRootRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	base := engine.GetRootRef()
	setQuad(t, ctx, ws, "a", "b")
	first := engine.GetRootRef()
	install(base)
	setQuad(t, ctx, ws, "c", "d")
	second := engine.GetRootRef()
	install(first)

	// Replace the World while the first run is held.
	h := newChangesHarness(le)
	release := make(chan struct{})
	h.hold <- release
	done := h.start(t, ctx, ws)
	h.next(t)
	install(second)
	close(release)
	if run := h.next(t); run.changes != nil {
		t.Fatalf("changes = %+v after the World was replaced during a run, want nil", run.changes)
	}
	h.expectIdle(t)

	// Replace it back while the loop waits.
	install(first)
	if run := h.next(t); run.changes != nil {
		t.Fatalf("changes = %+v after the World was replaced, want nil", run.changes)
	}
	h.expectIdle(t)

	// A wake without a change still brings empty changes.
	h.loop.Wake()
	if run := h.next(t); run.changes == nil || run.changes.Unknown || len(run.changes.Quads) != 0 {
		t.Fatalf("changes = %+v after a wake, want empty", run.changes)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not end")
	}
}
