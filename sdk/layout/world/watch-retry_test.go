package s4wave_layout_world_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_layout "github.com/s4wave/spacewave/sdk/layout"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
)

// failOnceWorld is a WorldState whose next object lookup fails while fail is
// set.
type failOnceWorld struct {
	world.WorldState
	fail atomic.Bool
}

// GetObject fails once as a storage read does, then reads the World.
func (w *failOnceWorld) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if w.fail.CompareAndSwap(true, false) {
		return nil, false, errors.New("storage unavailable")
	}
	return w.WorldState.GetObject(ctx, key)
}

// TestObjectLayoutWatchRecoversFromFailedRead checks that a layout still shows
// later edits after one read of the World fails.
func TestObjectLayoutWatchRecoversFromFailedRead(t *testing.T) {
	// Seed a layout object.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const objectKey = "object-layout/retry"
	write := world.NewEngineWorldState(tb.Engine, true)
	if _, _, err := space_world_ops.InitObjectLayout(ctx, write, tb.Volume.GetPeerID(), objectKey, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Open the layout on a World that fails its next read, and watch it.
	read := &failOnceWorld{WorldState: world.NewEngineWorldState(tb.Engine, true)}
	invoker, cleanup, err := s4wave_layout_world.ObjectLayoutFactory(ctx, tb.Logger, tb.Bus, tb.Engine, read, objectKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	stream := newLayoutWatchSeedStream(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = invoker.InvokeMethod(s4wave_layout.SRPCLayoutHostServiceID, "WatchLayoutModel", stream)
	}()
	t.Cleanup(func() {
		stream.cancel()
		<-done
	})
	<-stream.sent
	read.fail.Store(true)

	// Edit the layout elsewhere.
	if _, _, err := world.AccessWorldObject(ctx, write, objectKey, true, func(bcs *block.Cursor) error {
		layout, err := block.UnmarshalBlock[s4wave_layout_world.ObjectLayout](ctx, bcs)
		if err != nil {
			return err
		}
		layout.LayoutModel.Layout.Id = "remote-edit"
		bcs.SetBlock(layout, true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The edit arrives after the failed read.
	select {
	case data := <-stream.sent:
		var model s4wave_layout.LayoutModel
		if err := model.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		if got := model.GetLayout().GetId(); got != "remote-edit" {
			t.Fatalf("layout root is %q, want remote-edit", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not recover from a failed read")
	}
	if read.fail.Load() {
		t.Fatal("no read failed")
	}
}
