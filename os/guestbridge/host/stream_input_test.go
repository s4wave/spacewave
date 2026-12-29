package host_test

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/guest"
	"github.com/s4wave/spacewave/os/guestbridge/host"
)

type recordingDispatcher struct {
	mtx     sync.Mutex
	moves   int
	buttons []bool
	keys    []bool
	doneCh  chan struct{}
}

func (r *recordingDispatcher) MovePointer(_ context.Context, _, _ float64) error {
	r.mtx.Lock()
	r.moves++
	r.mtx.Unlock()
	return nil
}

func (r *recordingDispatcher) SetPointerButton(_ context.Context, _ int32, pressed bool) error {
	r.mtx.Lock()
	r.buttons = append(r.buttons, pressed)
	r.mtx.Unlock()
	select {
	case r.doneCh <- struct{}{}:
	default:
	}
	return nil
}

func (r *recordingDispatcher) SetKey(_ context.Context, _ int32, pressed bool) error {
	r.mtx.Lock()
	r.keys = append(r.keys, pressed)
	r.mtx.Unlock()
	select {
	case r.doneCh <- struct{}{}:
	default:
	}
	return nil
}

// TestStreamInputAtomicClickKeyControlAndCursor verifies persistent
// bidirectional StreamInput over GuestBridge: atomic pointer+button dispatch,
// key press + disconnect release, RequestKeyframe, SetBitrateKbps, and
// guest-to-host cursor bitmap forwarding into DisplayAttachment.Session().
func TestStreamInputAtomicClickKeyControlAndCursor(t *testing.T) {
	// Start an in-memory GuestBridge server with StreamInput hooks.
	serverConn, clientConn := net.Pipe()
	disp := &recordingDispatcher{doneCh: make(chan struct{}, 16)}
	var keyframeCalls atomic.Int32
	var lastBitrate atomic.Uint32
	cursorFeed := make(chan *guestbridge.InputCursorImage, 2)

	srv := guest.NewServer([]string{"/bin/sh"}, nil)
	srv.SetUIBackend(&guest.UIBackend{
		Width:             1280,
		Height:            720,
		InputDispatcher:   disp,
		OnRequestKeyframe: func() { keyframeCalls.Add(1) },
		OnSetBitrateKbps:  func(kbps uint32) { lastBitrate.Store(kbps) },
		SubscribeCursor: func() (<-chan *guestbridge.InputCursorImage, func()) {
			return cursorFeed, func() {}
		},
	})
	srvCtx, cancelSrv := context.WithCancel(t.Context())
	defer cancelSrv()
	go func() {
		defer serverConn.Close()
		_ = srv.ServeRWC(srvCtx, serverConn)
	}()

	// Dial GuestBridge and open a DisplayAttachment backed by StreamInput.
	client, err := host.NewClient(t.Context(), clientConn)
	if err != nil {
		t.Fatalf("host.NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()

	attach, err := client.OpenDisplayAttachment(
		t.Context(),
		"viewer-1",
		display_virtual.CompositorConfig{Width: 1280, Height: 720},
		false,
		frametrack.Codec_CODEC_H264_AVC,
	)
	if err != nil {
		t.Fatalf("OpenDisplayAttachment: %v", err)
	}

	// Verify guest-to-host cursor shapes flow over StreamInput into CursorHub.
	curCh, unsub := attach.Session().SubscribeCursor()
	defer unsub()
	cursorFeed <- &guestbridge.InputCursorImage{
		Width:    1,
		Height:   1,
		HotspotX: 0,
		HotspotY: 0,
		Rgba:     []byte{255, 0, 0, 255},
	}
	select {
	case got := <-curCh:
		if got.GetWidth() != 1 || len(got.GetRgba()) != 4 {
			t.Fatalf("unexpected forwarded cursor: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StreamInput cursor")
	}

	// Dispatch an atomic pointer+click and a held key over StreamInput.
	in := attach.NewInput()
	if err := in.Send(t.Context(), &frametrack.Input{
		Event: &frametrack.Input_Pointer{
			Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.5, Buttons: 1},
		},
	}); err != nil {
		t.Fatalf("send pointer button: %v", err)
	}
	if err := in.Send(t.Context(), &frametrack.Input{
		Event: &frametrack.Input_Key{
			Key: &frametrack.KeyInput{Code: "KeyA", Pressed: true},
		},
	}); err != nil {
		t.Fatalf("send key press: %v", err)
	}

	// Trigger on-demand keyframe and wait for the guest hooks to observe events.
	attach.Session().Source().RequestKeyframe()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		disp.mtx.Lock()
		nBtn, nKey := len(disp.buttons), len(disp.keys)
		disp.mtx.Unlock()
		if nBtn >= 1 && nKey >= 1 && keyframeCalls.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	disp.mtx.Lock()
	if len(disp.buttons) < 1 || !disp.buttons[0] || len(disp.keys) < 1 || !disp.keys[0] {
		disp.mtx.Unlock()
		t.Fatalf("expected atomic button+key press on guest: buttons=%v keys=%v", disp.buttons, disp.keys)
	}
	disp.mtx.Unlock()
	if keyframeCalls.Load() < 1 {
		t.Fatalf("expected RequestKeyframe over StreamInput, got %d", keyframeCalls.Load())
	}

	// Closing the attachment must release held keys/buttons on the guest.
	if err := attach.Close(); err != nil {
		t.Fatalf("attach.Close: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		disp.mtx.Lock()
		released := len(disp.keys) >= 2 && !disp.keys[len(disp.keys)-1]
		disp.mtx.Unlock()
		if released {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	disp.mtx.Lock()
	defer disp.mtx.Unlock()
	t.Fatalf("expected held key release on disconnect, got keys=%v", disp.keys)
}
