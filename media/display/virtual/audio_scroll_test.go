package virtual

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/frametrack"
)

// TestAudioHubFanoutAndDropOldest verifies non-blocking audio delivery and
// drop-oldest ring overflow behavior when a viewer falls behind.
func TestAudioHubFanoutAndDropOldest(t *testing.T) {
	hub := NewAudioHub()
	defer hub.Close()

	ch, release := hub.Subscribe()
	defer release()

	// Publish more chunks than audioSubscriberBuffer without reading; Publish
	// must never block and must retain the newest audioSubscriberBuffer chunks.
	total := audioSubscriberBuffer + 3
	for i := range total {
		hub.Publish(&frametrack.AudioFrame{
			SampleRate: 48000,
			Channels:   2,
			PcmS16Le:   []byte{byte(i), 0, 0, 0},
		})
	}

	var got []byte
	for range audioSubscriberBuffer {
		select {
		case f := <-ch:
			got = append(got, f.GetPcmS16Le()[0])
		case <-time.After(time.Second):
			t.Fatal("timed out draining audio hub")
		}
	}
	if len(got) != audioSubscriberBuffer || got[0] != 3 || got[len(got)-1] != byte(total-1) {
		t.Fatalf("expected newest chunks [3..%d], got %v", total-1, got)
	}
}

type scrollTestDispatcher struct {
	dx, dy float64
	called bool
}

func (d *scrollTestDispatcher) MovePointer(_ context.Context, _, _ float64) error         { return nil }
func (d *scrollTestDispatcher) SetPointerButton(_ context.Context, _ int32, _ bool) error { return nil }
func (d *scrollTestDispatcher) SetKey(_ context.Context, _ int32, _ bool) error           { return nil }
func (d *scrollTestDispatcher) Scroll(_ context.Context, dx, dy float64) error {
	d.dx, d.dy, d.called = dx, dy, true
	return nil
}

// TestInputSinkDispatchesScroll verifies ScrollInput events reach ScrollDispatcher.
func TestInputSinkDispatchesScroll(t *testing.T) {
	disp := &scrollTestDispatcher{}
	sess := NewInputSession(t.Context(), 1920, 1080, disp)
	sink := sess.NewInput()

	err := sink.Send(t.Context(), &frametrack.Input{
		Event: &frametrack.Input_Scroll{
			Scroll: &frametrack.ScrollInput{DeltaX: -16, DeltaY: 48},
		},
	})
	if err != nil {
		t.Fatalf("Send(scroll): %v", err)
	}
	if !disp.called || disp.dx != -16 || disp.dy != 48 {
		t.Fatalf("unexpected scroll dispatch: called=%v dx=%v dy=%v", disp.called, disp.dx, disp.dy)
	}
}
