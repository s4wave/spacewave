package virtual

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/frametrack"
)

// TestCursorHubDedupAndLatestWins verifies that CursorHub skips identical
// consecutive cursor shapes and delivers updated RGBA shapes cleanly.
func TestCursorHubDedupAndLatestWins(t *testing.T) {
	// Subscribe one viewer to a fresh CursorHub.
	hub := NewCursorHub()
	defer hub.Close()
	ch, unsub := hub.Subscribe()
	defer unsub()

	// Publish a 2x2 RGBA cursor and verify immediate delivery.
	rgbaA := []byte{
		255, 0, 0, 255, 0, 255, 0, 255,
		0, 0, 255, 255, 255, 255, 255, 255,
	}
	hub.Publish(&frametrack.CursorImage{Width: 2, Height: 2, HotspotX: 1, HotspotY: 1, Rgba: rgbaA})
	select {
	case cur := <-ch:
		if cur.GetWidth() != 2 || cur.GetHeight() != 2 || cur.GetHotspotX() != 1 || cur.GetHotspotY() != 1 || cur.GetHidden() {
			t.Fatalf("unexpected cursor A: %+v", cur)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cursor A")
	}

	// Re-publishing the exact same RGBA bytes + hotspot must deduplicate.
	hub.Publish(&frametrack.CursorImage{Width: 2, Height: 2, HotspotX: 1, HotspotY: 1, Rgba: append([]byte(nil), rgbaA...)})
	select {
	case dup := <-ch:
		t.Fatalf("expected duplicate cursor to be deduplicated, got %+v", dup)
	case <-time.After(30 * time.Millisecond):
	}

	// Changing hotspot or pixels must publish immediately.
	hub.Publish(&frametrack.CursorImage{Width: 2, Height: 2, HotspotX: 0, HotspotY: 0, Rgba: rgbaA})
	select {
	case cur := <-ch:
		if cur.GetHotspotX() != 0 || cur.GetHotspotY() != 0 {
			t.Fatalf("unexpected updated hotspot: %+v", cur)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for updated cursor")
	}
}

// blockingDispatcher blocks MovePointer until released so tests can confirm
// InputSession.mtx is not held across dispatcher I/O.
type blockingDispatcher struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingDispatcher) MovePointer(_ context.Context, _, _ float64) error {
	close(b.started)
	<-b.release
	return nil
}

func (b *blockingDispatcher) SetPointerButton(_ context.Context, _ int32, _ bool) error { return nil }
func (b *blockingDispatcher) SetKey(_ context.Context, _ int32, _ bool) error           { return nil }

// TestInputSinkReleasesLockDuringDispatcherIO verifies that a blocking
// dispatcher call does not prevent a second viewer's key or FrameAck event from
// acquiring InputSession.mtx.
func TestInputSinkReleasesLockDuringDispatcherIO(t *testing.T) {
	// Start a blocking MovePointer on sink1.
	disp := &blockingDispatcher{started: make(chan struct{}), release: make(chan struct{})}
	sess := NewInputSession(t.Context(), 1920, 1080, disp)
	sink1 := sess.NewInput()
	sink2 := sess.NewInput()

	moveDone := make(chan error, 1)
	go func() {
		moveDone <- sink1.Send(t.Context(), &frametrack.Input{
			Event: &frametrack.Input_Pointer{
				Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.5},
			},
		})
	}()
	<-disp.started

	// While sink1 is blocked inside MovePointer, sink2's key press must acquire
	// s.mtx and complete immediately without blocking.
	keyDone := make(chan error, 1)
	go func() {
		keyDone <- sink2.Send(t.Context(), &frametrack.Input{
			Event: &frametrack.Input_Key{
				Key: &frametrack.KeyInput{Code: "KeyA", Pressed: true},
			},
		})
	}()
	select {
	case err := <-keyDone:
		if err != nil {
			t.Fatalf("sink2 key failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sink2 blocked on InputSession.mtx held across MovePointer I/O")
	}

	close(disp.release)
	if err := <-moveDone; err != nil {
		t.Fatalf("sink1 move failed: %v", err)
	}
}
