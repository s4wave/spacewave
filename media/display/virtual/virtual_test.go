package virtual_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	db_testbed "github.com/s4wave/spacewave/db/testbed"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/track"
	"github.com/sirupsen/logrus"
)

// recordedInput captures one pointer or key event dispatched by InputSession.
type recordedInput struct {
	kind    string
	code    int32
	pressed bool
	x       float64
	y       float64
}

// recordingDispatcher records every pointer/key transition in arrival order.
type recordingDispatcher struct {
	mtx    sync.Mutex
	events []recordedInput
}

// MovePointer records a pointer motion event.
func (d *recordingDispatcher) MovePointer(_ context.Context, x, y float64) error {
	d.mtx.Lock()
	d.events = append(d.events, recordedInput{kind: "move", x: x, y: y})
	d.mtx.Unlock()
	return nil
}

// SetPointerButton records a pointer button transition.
func (d *recordingDispatcher) SetPointerButton(_ context.Context, buttonCode int32, pressed bool) error {
	d.mtx.Lock()
	d.events = append(d.events, recordedInput{kind: "button", code: buttonCode, pressed: pressed})
	d.mtx.Unlock()
	return nil
}

// SetKey records a keyboard key transition.
func (d *recordingDispatcher) SetKey(_ context.Context, keyCode int32, pressed bool) error {
	d.mtx.Lock()
	d.events = append(d.events, recordedInput{kind: "key", code: keyCode, pressed: pressed})
	d.mtx.Unlock()
	return nil
}

// snapshot returns a copy of all recorded events.
func (d *recordingDispatcher) snapshot() []recordedInput {
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return slices.Clone(d.events)
}

// TestSelectEncoderAndCompositorLaunch verifies VAAPI vs software x264/JPEG
// encoder selection and nested KWin vs wlroots headless Wayland configs.
func TestSelectEncoderAndCompositorLaunch(t *testing.T) {
	// GPU card reserved + VAAPI available selects hardware VAAPI H.264.
	vaapiSel := virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true)
	if vaapiSel.Backend != virtual.EncoderVAAPI || !vaapiSel.HardwareAccelerated || vaapiSel.Codec != frametrack.Codec_CODEC_H264_AVC {
		t.Fatalf("unexpected VAAPI selection: %+v", vaapiSel)
	}
	if pipe := virtual.BuildGStreamerPipeline(vaapiSel, 1280, 720, 30); !bytes.Contains([]byte(pipe), []byte("vaapih264enc")) {
		t.Fatalf("expected vaapih264enc in pipeline: %q", pipe)
	}

	// Without a reserved GPU card, H.264 falls back to software x264.
	x264Sel := virtual.SelectEncoder(false, frametrack.Codec_CODEC_H264_AVC, true)
	if x264Sel.Backend != virtual.EncoderSoftwareX264 || x264Sel.HardwareAccelerated || x264Sel.Codec != frametrack.Codec_CODEC_H264_AVC {
		t.Fatalf("unexpected x264 fallback selection: %+v", x264Sel)
	}
	if pipe := virtual.BuildGStreamerPipeline(x264Sel, 1280, 720, 30); !bytes.Contains([]byte(pipe), []byte("x264enc")) {
		t.Fatalf("expected x264enc in pipeline: %q", pipe)
	}

	// Explicit JPEG preference selects software JPEG fallback.
	jpegSel := virtual.SelectEncoder(false, frametrack.Codec_CODEC_JPEG, false)
	if jpegSel.Backend != virtual.EncoderSoftwareJPEG || jpegSel.HardwareAccelerated || jpegSel.Codec != frametrack.Codec_CODEC_JPEG {
		t.Fatalf("unexpected JPEG selection: %+v", jpegSel)
	}

	// Verify headless KWin and wlroots compositor launch configs.
	kwin, err := virtual.BuildCompositorLaunch(virtual.CompositorConfig{
		Kind:            virtual.CompositorKWinHeadless,
		Width:           1920,
		Height:          1080,
		GPUCardReserved: true,
		RenderNode:      "/dev/dri/renderD128",
	})
	if err != nil {
		t.Fatalf("BuildCompositorLaunch(kwin): %v", err)
	}
	if kwin.Binary != "kwin_wayland" || !slices.Contains(kwin.Args, "--virtual") {
		t.Fatalf("unexpected KWin launch: %+v", kwin)
	}

	wlr, err := virtual.BuildCompositorLaunch(virtual.CompositorConfig{
		Kind: virtual.CompositorWlrootsHeadless,
	})
	if err != nil {
		t.Fatalf("BuildCompositorLaunch(wlroots): %v", err)
	}
	if !slices.Contains(wlr.Env, "WLR_BACKENDS=headless") || !slices.Contains(wlr.Env, "WLR_LIBINPUT_NO_DEVICES=1") {
		t.Fatalf("unexpected wlroots env: %v", wlr.Env)
	}
}

// TestVirtualDisplaySourceFrametrackAndZeroWorldCommits proves frames flow from
// VirtualDisplaySource through media/frametrack.TrackSource with zero World
// commits and measures local virtual display frame + input round-trip latency.
func TestVirtualDisplaySourceFrametrackAndZeroWorldCommits(t *testing.T) {
	// Open a real in-memory World engine to assert zero World commits during streaming.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	dtb, err := db_testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatalf("db_testbed.NewTestbed: %v", err)
	}
	defer dtb.Release()
	tb, err := world_testbed.NewTestbed(dtb)
	if err != nil {
		t.Fatalf("world_testbed.NewTestbed: %v", err)
	}
	defer tb.Release()
	headBefore, err := tb.Engine.SyncThrough(ctx, 0)
	if err != nil {
		t.Fatalf("SyncThrough(before): %v", err)
	}

	// Create a VirtualDisplaySource + InputSession and wrap with frametrack.TrackSource.
	disp := &recordingDispatcher{}
	sel := virtual.SelectEncoder(false, frametrack.Codec_CODEC_JPEG, false)
	sess := virtual.NewSession(ctx, virtual.CompositorConfig{Width: 320, Height: 180}, sel, disp, nil)
	defer sess.Close()
	trackSrc := frametrack.TrackSource(sess.Source())
	sink := sess.NewInput()
	defer sink.Close()

	// Stream 20 frames + input events and measure round-trip latency.
	img := image.NewNRGBA(image.Rect(0, 0, 320, 180))
	for y := range 180 {
		for x := range 320 {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 200, A: 255})
		}
	}
	const iterations = 20
	var totalRTT time.Duration
	for i := range iterations {
		start := time.Now()
		if err := sink.Send(ctx, &frametrack.Input{
			Event: &frametrack.Input_Pointer{
				Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.25},
			},
		}); err != nil {
			t.Fatalf("sink.Send(%d): %v", i, err)
		}
		if err := sess.Source().PushRawImage(img, time.Now()); err != nil {
			t.Fatalf("PushRawImage(%d): %v", i, err)
		}
		hdr, frame, err := trackSrc.ReadFrame(ctx)
		if err != nil {
			t.Fatalf("ReadFrame(%d): %v", i, err)
		}
		totalRTT += time.Since(start)
		if hdr == nil || len(hdr.GetFormat()) == 0 || !frame.GetKeyframe() {
			t.Fatalf("unexpected frame %d: hdr=%v keyframe=%v", i, hdr, frame.GetKeyframe())
		}
		if i == 0 {
			decoded, err := jpeg.Decode(bytes.NewReader(frame.GetData()))
			if err != nil {
				t.Fatalf("jpeg.Decode: %v", err)
			}
			if decoded.Bounds().Dx() != 320 || decoded.Bounds().Dy() != 180 {
				t.Fatalf("decoded bounds = %v, want 320x180", decoded.Bounds())
			}
		}
	}
	avgRTT := totalRTT / iterations
	t.Logf("measured local virtual display frame+input round-trip: avg=%s over %d frames (baseline=18ms, target<=100ms)", avgRTT, iterations)
	if avgRTT > 100*time.Millisecond {
		t.Fatalf("virtual display frame+input RTT %s exceeded 100ms target", avgRTT)
	}

	// Verify ZERO World commits occurred during display streaming and input.
	headAfter, err := tb.Engine.SyncThrough(ctx, 0)
	if err != nil {
		t.Fatalf("SyncThrough(after): %v", err)
	}
	if headAfter != headBefore {
		t.Fatalf("World seqno advanced during virtual display streaming: before=%d after=%d", headBefore, headAfter)
	}
}

// TestVirtualInputSinkRefcountedReleaseOnDisconnectAndLeaseRevoke presses
// overlapping and distinct keys and mouse buttons across two viewers,
// disconnects viewer 1 mid-key-hold, then revokes the control lease, verifying
// every held key and button emits an explicit release event (zero stuck keys).
func TestVirtualInputSinkRefcountedReleaseOnDisconnectAndLeaseRevoke(t *testing.T) {
	ctx := t.Context()
	disp := &recordingDispatcher{}
	inputSess := virtual.NewInputSession(ctx, 1280, 720, disp)
	v1 := inputSess.NewInput()
	v2 := inputSess.NewInput()

	// Viewer 1 presses ControlLeft, KeyA, and left mouse button (bit 0 -> 0x110).
	for _, ev := range []*frametrack.Input{
		{Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "ControlLeft", Pressed: true}}},
		{Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "KeyA", Pressed: true}}},
		{Event: &frametrack.Input_Pointer{Pointer: &frametrack.PointerInput{X: 0.25, Y: 0.5, Buttons: 1 << 0}}},
	} {
		if err := v1.Send(ctx, ev); err != nil {
			t.Fatalf("v1.Send: %v", err)
		}
	}

	// Viewer 2 presses ControlLeft (shared), ShiftLeft, and right button (bit 1 -> 0x111).
	for _, ev := range []*frametrack.Input{
		{Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "ControlLeft", Pressed: true}}},
		{Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "ShiftLeft", Pressed: true}}},
		{Event: &frametrack.Input_Pointer{Pointer: &frametrack.PointerInput{X: 0.75, Y: 0.5, Buttons: 1 << 1}}},
	} {
		if err := v2.Send(ctx, ev); err != nil {
			t.Fatalf("v2.Send: %v", err)
		}
	}
	if keys, buttons := inputSess.HeldCounts(); keys != 3 || buttons != 2 {
		t.Fatalf("HeldCounts before disconnect = (%d, %d), want (3, 2)", keys, buttons)
	}

	// Disconnect Viewer 1 mid-key-hold: KeyA and 0x110 MUST release, while
	// shared ControlLeft stays pressed because Viewer 2 still holds it.
	if err := v1.Close(); err != nil {
		t.Fatalf("v1.Close: %v", err)
	}
	if keys, buttons := inputSess.HeldCounts(); keys != 2 || buttons != 1 {
		t.Fatalf("HeldCounts after v1 disconnect = (%d, %d), want (2, 1)", keys, buttons)
	}

	// Revoke the control lease: ControlLeft, ShiftLeft, and 0x111 MUST all release.
	if err := inputSess.RevokeLease(errors.New("control lease revoked")); err != nil {
		t.Fatalf("RevokeLease: %v", err)
	}
	if keys, buttons := inputSess.HeldCounts(); keys != 0 || buttons != 0 {
		t.Fatalf("HeldCounts after RevokeLease = (%d, %d), want (0, 0)", keys, buttons)
	}
	if err := v2.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Key{Key: &frametrack.KeyInput{Code: "KeyB", Pressed: true}},
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after RevokeLease, got %v", err)
	}

	// Verify net pressed count for EVERY key and button code is exactly 0.
	netPressed := make(map[string]int)
	for _, ev := range disp.snapshot() {
		if ev.kind != "key" && ev.kind != "button" {
			continue
		}
		k := ev.kind + ":" + strconv.Itoa(int(ev.code))
		if ev.pressed {
			netPressed[k]++
		} else {
			netPressed[k]--
		}
	}
	for k, n := range netPressed {
		if n != 0 {
			t.Fatalf("stuck input code %q has net pressed count %d (want 0)", k, n)
		}
	}
}

// TestVirtualDisplayPacerAndHiDPIResize verifies closed-loop FrameAck bitrate/FPS
// backoff and recovery, even-pixel HiDPI DisplayResize clamping, and aligned
// pointer mapping after a resize event.
func TestVirtualDisplayPacerAndHiDPIResize(t *testing.T) {
	// Construct an H.264 VirtualDisplaySource and bind it to an InputSession.
	ctx := t.Context()
	sel := virtual.SelectEncoder(false, frametrack.Codec_CODEC_H264_AVC, false)
	var resizedW, resizedH, resizedScale uint32
	var idrRequests int
	src := virtual.NewVirtualDisplaySource(sel, func() { idrRequests++ })
	src.SetResizeCallback(func(w, h, scaleMilli uint32) {
		resizedW, resizedH, resizedScale = w, h, scaleMilli
	})
	disp := &recordingDispatcher{}
	sess := virtual.NewInputSession(ctx, virtual.DefaultWidth, virtual.DefaultHeight, disp)
	sess.SetFeedbackHooks(
		func(ack *frametrack.FrameAck) { src.RecordFrameAck(ack) },
		src.ApplyResize,
	)
	sink := sess.NewInput()
	defer func() { _ = sink.Close() }()

	// Send a high-wait dropped FrameAck and confirm bitrate and FPS back off.
	base := src.Pacer().Snapshot()
	seq := src.Pacer().NextFrameSequence()
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
			GroupSequence: 1,
			FrameSequence: seq,
			ViewerWaitUs:  60_000,
			Dropped:       true,
		}},
	}); err != nil {
		t.Fatalf("Send(FrameAck drop): %v", err)
	}
	afterDrop := src.Pacer().Snapshot()
	if afterDrop.TargetBitrateKbps >= base.TargetBitrateKbps {
		t.Fatalf("expected bitrate backoff after drop: base=%d after=%d", base.TargetBitrateKbps, afterDrop.TargetBitrateKbps)
	}
	if afterDrop.DroppedAcks != 1 || afterDrop.TotalAcks != 1 {
		t.Fatalf("unexpected ACK counts: %+v", afterDrop)
	}

	// Send healthy low-wait ACKs and confirm bitrate ramps back up.
	seq2 := src.Pacer().NextFrameSequence()
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
			GroupSequence: 1,
			FrameSequence: seq2,
			ViewerWaitUs:  4_000,
			Dropped:       false,
		}},
	}); err != nil {
		t.Fatalf("Send(FrameAck healthy): %v", err)
	}
	afterHealthy := src.Pacer().Snapshot()
	if afterHealthy.TargetBitrateKbps <= afterDrop.TargetBitrateKbps {
		t.Fatalf("expected bitrate recovery after healthy ACK: drop=%d healthy=%d", afterDrop.TargetBitrateKbps, afterHealthy.TargetBitrateKbps)
	}

	// Send an odd Retina DisplayResize and confirm even H.264 clamping + aligned pointer coords.
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Resize{Resize: &frametrack.DisplayResize{
			Width:      2561,
			Height:     1601,
			ScaleMilli: 2000,
		}},
	}); err != nil {
		t.Fatalf("Send(DisplayResize): %v", err)
	}
	if resizedW != 2560 || resizedH != 1600 || resizedScale != 2000 {
		t.Fatalf("resize callback = %dx%d@%d, want 2560x1600@2000", resizedW, resizedH, resizedScale)
	}
	if idrRequests != 1 {
		t.Fatalf("expected 1 IDR keyframe request on resize, got %d", idrRequests)
	}
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Pointer{Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.5}},
	}); err != nil {
		t.Fatalf("Send(Pointer after resize): %v", err)
	}
	events := disp.snapshot()
	if len(events) == 0 || events[len(events)-1].x != 1280 || events[len(events)-1].y != 800 {
		t.Fatalf("expected pointer at (1280, 800) after 2560x1600 resize, got %+v", events)
	}
}

// TestVirtualDisplayFixedResolutionIgnoresResizeForPointer verifies that when
// no resize hook is bound, a viewer DisplayResize does not skew pointer
// coordinates away from the fixed compositor dimensions.
func TestVirtualDisplayFixedResolutionIgnoresResizeForPointer(t *testing.T) {
	ctx := t.Context()
	disp := &recordingDispatcher{}
	inputSess := virtual.NewInputSession(ctx, 1280, 720, disp)
	sink := inputSess.NewInput()
	defer sink.Close()

	// Send a 2x Retina DisplayResize without an onResize hook.
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Resize{Resize: &frametrack.DisplayResize{
			Width:      2560,
			Height:     1440,
			ScaleMilli: 2000,
		}},
	}); err != nil {
		t.Fatalf("Send(DisplayResize): %v", err)
	}

	// Confirm (0.5, 0.5) still maps to the center of 1280x720, not 2560x1440.
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Pointer{Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.5}},
	}); err != nil {
		t.Fatalf("Send(Pointer): %v", err)
	}
	events := disp.snapshot()
	if len(events) == 0 || events[len(events)-1].x != 640 || events[len(events)-1].y != 360 {
		t.Fatalf("expected pointer at (640, 360) for fixed 1280x720 display, got %+v", events)
	}
}

// TestVirtualDisplaySessionCreditPacing verifies that NewSession wires FrameAck
// hooks automatically and seals a backed-up delta GOP once 2 frames are in flight.
func TestVirtualDisplaySessionCreditPacing(t *testing.T) {
	// Create a live H.264 session and verify FrameAck updates its FramePacer.
	ctx := t.Context()
	var idrRequests int
	var targetBitrates []uint32
	sel := virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true)
	sess := virtual.NewSession(ctx, virtual.CompositorConfig{Width: 1280, Height: 720, RefreshHz: 60}, sel, nil, func() {
		idrRequests++
	})
	defer func() { _ = sess.Close() }()
	sess.Source().Pacer().SetTargetCallback(func(bitrateKbps, _ uint32) {
		targetBitrates = append(targetBitrates, bitrateKbps)
	})
	sink := sess.NewInput()
	defer func() { _ = sink.Close() }()

	// Emit frame 1 (keyframe), acknowledge it to activate ACK pacing, then emit
	// frames 2 and 3 without acknowledging them so 2 frames are in flight.
	fmt := &frametrack.PictureFormat{
		Codec:              frametrack.Codec_CODEC_H264_AVC,
		Width:              1280,
		Height:             720,
		DecoderDescription: []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x01, 0x67, 0x01, 0x00, 0x01, 0x68},
	}
	now := time.Now()
	sess.Source().PushOwnedEncodedFrameTimed(fmt, []byte{0, 0, 0, 1, 0x65}, true, now, 0, 0)
	if _, _, err := sess.Source().ReadFrame(ctx); err != nil {
		t.Fatalf("ReadFrame(1): %v", err)
	}
	if err := sink.Send(ctx, &frametrack.Input{
		Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
			GroupSequence: 1,
			FrameSequence: 1,
			ViewerWaitUs:  50_000,
			Dropped:       false,
		}},
	}); err != nil {
		t.Fatalf("Send(FrameAck 1): %v", err)
	}
	if len(targetBitrates) == 0 {
		t.Fatal("expected SetTargetCallback to fire on high viewer wait")
	}

	// Push and read six unacknowledged deltas (sequences 2..7 -> 6 in flight).
	for range 6 {
		if !sess.Source().PushOwnedEncodedFrameTimed(fmt, []byte{0, 0, 0, 1, 0x41}, false, now, 0, 0) {
			t.Fatal("expected delta under credit limit to be accepted")
		}
		if _, _, err := sess.Source().ReadFrame(ctx); err != nil {
			t.Fatalf("ReadFrame(delta): %v", err)
		}
	}

	// Next delta must be gated by ShouldPaceBack and request a recovery IDR.
	if sess.Source().PushOwnedEncodedFrameTimed(fmt, []byte{0, 0, 0, 1, 0x41}, false, now, 0, 0) {
		t.Fatal("expected delta over 6-frame credit limit to be dropped")
	}
	if idrRequests != 1 {
		t.Fatalf("idrRequests = %d, want 1", idrRequests)
	}
}

// TestVirtualDisplayReconnectSequenceAlignment verifies that VirtualDisplaySource
// stamps its FramePacer sequence onto track.Frame.FrameIndex and frametrack.Pictures
// echoes it back so reconnecting viewers never desync or trigger IDR storms.
func TestVirtualDisplayReconnectSequenceAlignment(t *testing.T) {
	ctx := t.Context()
	var idrRequests int
	sel := virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true)
	sess := virtual.NewSession(ctx, virtual.CompositorConfig{Width: 1280, Height: 720, RefreshHz: 60}, sel, nil, func() {
		idrRequests++
	})
	defer func() { _ = sess.Close() }()
	trackSrc := frametrack.TrackSource(sess.Source())
	sink1 := sess.NewInput()

	fmt := &frametrack.PictureFormat{
		Codec:              frametrack.Codec_CODEC_H264_AVC,
		Width:              1280,
		Height:             720,
		DecoderDescription: []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x01, 0x67, 0x01, 0x00, 0x01, 0x68},
	}
	now := time.Now()
	var viewer1 frametrack.Pictures
	var lastHdr *track.GroupHeader

	// Viewer 1 consumes 10 frames (1 keyframe + 9 deltas) and acknowledges each.
	for i := range 10 {
		isKey := i == 0
		if !sess.Source().PushOwnedEncodedFrameTimed(fmt, []byte{0, 0, 0, 1, 0x41}, isKey, now, 1000, 2000) {
			t.Fatalf("viewer1 push %d dropped", i)
		}
		hdr, fr, err := trackSrc.ReadFrame(ctx)
		if err != nil {
			t.Fatalf("viewer1 ReadFrame %d: %v", i, err)
		}
		if hdr != nil {
			lastHdr = hdr
		}
		pkt := viewer1.Packet(&track.Packet{Header: lastHdr, Frame: fr})
		if pkt == nil || pkt.GetFrameSequence() != uint64(i+1) {
			t.Fatalf("viewer1 packet %d seq=%d, want %d", i, pkt.GetFrameSequence(), i+1)
		}
		if err := sink1.Send(ctx, &frametrack.Input{
			Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
				GroupSequence: 1,
				FrameSequence: pkt.GetFrameSequence(),
				ViewerWaitUs:  4000,
			}},
		}); err != nil {
			t.Fatalf("viewer1 ack %d: %v", i, err)
		}
	}
	_ = sink1.Close()

	// Viewer 2 reconnects with a fresh Pictures decoder; sequences must stay aligned
	// with host FramePacer (>10) with zero spurious IDR requests.
	sink2 := sess.NewInput()
	defer func() { _ = sink2.Close() }()
	var viewer2 frametrack.Pictures
	for i := range 10 {
		isKey := i == 0
		if !sess.Source().PushOwnedEncodedFrameTimed(fmt, []byte{0, 0, 0, 1, 0x41}, isKey, now, 1000, 2000) {
			t.Fatalf("viewer2 push %d dropped (idrRequests=%d)", i, idrRequests)
		}
		hdr, fr, err := trackSrc.ReadFrame(ctx)
		if err != nil {
			t.Fatalf("viewer2 ReadFrame %d: %v", i, err)
		}
		if hdr != nil {
			lastHdr = hdr
		}
		pkt := viewer2.Packet(&track.Packet{Header: lastHdr, Frame: fr})
		wantSeq := uint64(10 + i + 1)
		if pkt == nil || pkt.GetFrameSequence() != wantSeq {
			t.Fatalf("viewer2 packet %d seq=%d, want %d", i, pkt.GetFrameSequence(), wantSeq)
		}
		if err := sink2.Send(ctx, &frametrack.Input{
			Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
				GroupSequence: 2,
				FrameSequence: pkt.GetFrameSequence(),
				ViewerWaitUs:  4000,
			}},
		}); err != nil {
			t.Fatalf("viewer2 ack %d: %v", i, err)
		}
	}
	if idrRequests != 0 {
		t.Fatalf("expected 0 spurious IDR requests after reconnect, got %d", idrRequests)
	}
	if snap := sess.Source().Pacer().Snapshot(); snap.InFlightFrames != 0 {
		t.Fatalf("expected 0 in-flight frames after viewer2 ACKs, got %+v", snap)
	}
}

// TestVirtualDisplayDroppedAckTriggersRecoveryIDR verifies that when a viewer
// reports a dropped frame (which closes WebCodecs H.264 until the next keyframe),
// RecordFrameAck triggers a rate-limited recovery IDR so playback never hangs.
func TestVirtualDisplayDroppedAckTriggersRecoveryIDR(t *testing.T) {
	ctx := t.Context()
	var idrRequests int
	sel := virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true)
	sess := virtual.NewSession(ctx, virtual.CompositorConfig{Width: 1280, Height: 720, RefreshHz: 60}, sel, nil, func() {
		idrRequests++
	})
	defer func() { _ = sess.Close() }()
	sink := sess.NewInput()
	defer func() { _ = sink.Close() }()

	// A dropped FrameAck must trigger one recovery IDR; an immediate burst is coalesced.
	for i := range 3 {
		if err := sink.Send(ctx, &frametrack.Input{
			Event: &frametrack.Input_Ack{Ack: &frametrack.FrameAck{
				GroupSequence: 1,
				FrameSequence: uint64(i + 1),
				ViewerWaitUs:  2000,
				Dropped:       true,
			}},
		}); err != nil {
			t.Fatalf("Send(dropped ack %d): %v", i, err)
		}
	}
	if idrRequests != 1 {
		t.Fatalf("expected 1 coalesced recovery IDR on dropped FrameAck burst, got %d", idrRequests)
	}
}
