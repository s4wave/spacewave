package host

import (
	"bytes"
	"context"
	"image/png"
	"sync"
	"time"

	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// DisplayAttachment binds one sandbox's persistent GuestBridge Client to a
// VirtualDisplaySource and refcounted InputSession without opening a second
// socket or committing to World.
type DisplayAttachment struct {
	// session holds the VirtualDisplaySource and refcounted InputSession.
	session *display_virtual.Session
	// cancel stops the background frame capture loop.
	cancel context.CancelFunc
	// done closes once the background capture loop exits.
	done chan struct{}
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
}

// OpenDisplayAttachment opens a virtual display session over this persistent
// GuestBridge client, forwarding refcounted pointer/keyboard events via
// InjectInput / ReleaseAllInput and streaming frames into VirtualDisplaySource.
func (c *Client) OpenDisplayAttachment(
	ctx context.Context,
	sessionID string,
	compositor display_virtual.CompositorConfig,
	gpuCardReserved bool,
	preferredCodec frametrack.Codec,
) (*DisplayAttachment, error) {
	// Normalize compositor dimensions and select the hardware or software encoder.
	n := compositor.Normalize()
	if preferredCodec == frametrack.Codec_CODEC_UNKNOWN {
		preferredCodec = frametrack.Codec_CODEC_JPEG
	}
	encoder := display_virtual.SelectEncoder(gpuCardReserved, preferredCodec, gpuCardReserved)
	attachCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	// Open persistent bidirectional StreamInput when supported by the guest,
	// falling back transparently to unary InjectInput for older guests.
	inputStream, _ := c.StreamInput(attachCtx)
	dispatcher := &bridgeInputDispatcher{
		client:    c,
		sessionID: sessionID,
		width:     n.Width,
		height:    n.Height,
		stream:    inputStream,
		moveCh:    make(chan struct{}, 1),
	}
	go dispatcher.runPointerPump(attachCtx)

	// Wire VirtualDisplaySession with on-demand IDR and adaptive bitrate control.
	sess := display_virtual.NewSession(attachCtx, n, encoder, dispatcher, dispatcher.requestKeyframe)
	sess.Source().Pacer().SetTargetCallback(func(bitrateKbps, _ uint32) {
		dispatcher.setBitrateKbps(bitrateKbps)
	})
	if inputStream != nil {
		go dispatcher.runControlReader(attachCtx, sess)
	}

	// Pump live H.264/JPEG frames via StreamDisplay when supported, falling back
	// to CaptureRegion polling for minimal guests without a live encoder.
	done := make(chan struct{})
	interval := time.Second / time.Duration(max(uint32(1), n.RefreshHz))
	go func() {
		// Prefer continuous StreamDisplay; fall back to CaptureRegion polling if unavailable.
		defer close(done)
		if streamed := c.streamIntoSource(attachCtx, sess.Source(), n); streamed || attachCtx.Err() != nil {
			return
		}
		_ = c.captureIntoSource(attachCtx, sess.Source())

		// Poll CaptureRegion at the configured refresh cadence until Close.
		//gostyle:timer external
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-attachCtx.Done():
				return
			case <-ticker.C:
				_ = c.captureIntoSource(attachCtx, sess.Source())
			}
		}
	}()

	return &DisplayAttachment{
		session: sess,
		cancel:  cancel,
		done:    done,
	}, nil
}

// Source returns the frametrack.Source feeding frames from this attachment.
func (a *DisplayAttachment) Source() frametrack.Source {
	return a.session.Source()
}

// Session returns the underlying virtual display session for registration with
// media/display's SOURCE_SANDBOX_VIRTUAL registry.
func (a *DisplayAttachment) Session() *display_virtual.Session {
	return a.session
}

// NewInput creates a refcounted per-viewer frametrack.InputSink for this display.
func (a *DisplayAttachment) NewInput() frametrack.InputSink {
	return a.session.NewInput()
}

// ReleaseInput revokes active input leases and releases every held key and
// pointer button on this display attachment.
func (a *DisplayAttachment) ReleaseInput() error {
	return a.session.RevokeLease(context.Canceled)
}

// Close releases all held keys and buttons and stops the frame pump without
// closing the shared persistent GuestBridge mux.
func (a *DisplayAttachment) Close() error {
	var err error
	a.closeOnce.Do(func() {
		a.cancel()
		<-a.done
		err = a.session.Close()
	})
	return err
}

// streamIntoSource opens GuestBridge StreamDisplay and pushes encoded H.264/AVC
// or JPEG frames directly into source without PNG decode/re-encode overhead.
// Returns true once at least one frame was delivered.
func (c *Client) streamIntoSource(
	ctx context.Context,
	source *display_virtual.VirtualDisplaySource,
	cfg display_virtual.CompositorConfig,
) bool {
	// Open the continuous server-streaming display RPC over the persistent mux.
	strm, err := c.StreamDisplay(ctx, &guestbridge.StreamDisplayRequest{
		Width:  cfg.Width,
		Height: cfg.Height,
	})
	if err != nil {
		return false
	}

	// Relay every encoded frame directly into VirtualDisplaySource.
	var (
		received bool
		lastFmt  *frametrack.PictureFormat
	)
	for {
		frame, err := strm.Recv()
		if err != nil {
			return received
		}
		if len(frame.GetData()) == 0 {
			continue
		}
		codec := frametrack.Codec_CODEC_JPEG
		if frame.GetCodec() == "h264" {
			codec = frametrack.Codec_CODEC_H264_AVC
		}
		if frame.GetKeyframe() || lastFmt == nil {
			desc := frame.GetDecoderDescription()
			if lastFmt == nil ||
				lastFmt.GetCodec() != codec ||
				lastFmt.GetWidth() != frame.GetWidth() ||
				lastFmt.GetHeight() != frame.GetHeight() ||
				!bytes.Equal(lastFmt.GetDecoderDescription(), desc) {
				lastFmt = &frametrack.PictureFormat{
					Codec:              codec,
					Width:              frame.GetWidth(),
					Height:             frame.GetHeight(),
					DecoderDescription: desc,
				}
			}
		}
		capturedAt := time.UnixMilli(frame.GetCapturedAtUnixMs())
		if frame.GetCapturedAtUnixMs() == 0 {
			capturedAt = time.Now()
		}
		source.PushOwnedEncodedFrameTimed(
			lastFmt,
			frame.GetData(),
			frame.GetKeyframe(),
			capturedAt,
			frame.GetCapturedAtUs(),
			frame.GetEncodedAtUs(),
		)
		received = true
	}
}

// captureIntoSource pulls one lossless PNG frame over GuestBridge and pushes it
// into source as a frametrack picture.
func (c *Client) captureIntoSource(ctx context.Context, source *display_virtual.VirtualDisplaySource) error {
	// Fetch a lossless PNG frame from the guest over the persistent mux.
	resp, err := c.CaptureRegion(ctx, &guestbridge.CaptureRegionRequest{})
	if err != nil || len(resp.GetPngData()) == 0 {
		return err
	}

	// Decode the PNG and push it into VirtualDisplaySource with capture time.
	img, err := png.Decode(bytes.NewReader(resp.GetPngData()))
	if err != nil {
		return err
	}
	capturedAt := time.UnixMilli(resp.GetCapturedAtUnixMs())
	if resp.GetCapturedAtUnixMs() == 0 {
		capturedAt = time.Now()
	}
	return source.PushRawImage(img, capturedAt)
}

// bridgeInputDispatcher forwards deduplicated VirtualInputSink transitions over
// a persistent GuestBridge StreamInput RPC (falling back to unary InjectInput).
type bridgeInputDispatcher struct {
	// client is the shared persistent GuestBridge host client.
	client *Client
	// sessionID scopes refcounted input on the guest server.
	sessionID string
	// width is the logical display width in pixels.
	width uint32
	// height is the logical display height in pixels.
	height uint32
	// streamMtx serializes Send calls on stream and transitions to fallback.
	streamMtx sync.Mutex
	// stream is the persistent bidirectional StreamInput RPC when active.
	stream guestbridge.SRPCGuestUIInspectionService_StreamInputClient
	// mtx guards lastX, lastY, and movePending.
	mtx sync.Mutex
	// lastX is the last normalized X pointer coordinate.
	lastX float32
	// lastY is the last normalized Y pointer coordinate.
	lastY float32
	// movePending reports whether lastX/lastY have not yet been sent.
	movePending bool
	// pendingIDR requests an asynchronous IDR over StreamInput without blocking callers.
	pendingIDR bool
	// pendingBitrate holds the latest coalesced FramePacer bitrate target (0 if none).
	pendingBitrate uint32
	// moveCh wakes the coalescing pointer/control pump goroutine without blocking callers.
	moveCh chan struct{}
}

// sendStreamEvent sends ev on the persistent StreamInput stream when open.
// Returns true when sent over the stream, false if the caller should fall back
// to unary InjectInput.
func (d *bridgeInputDispatcher) sendStreamEvent(ev *guestbridge.InputStreamEvent) bool {
	// Serialize sends on the starpc stream and drop the handle on transport error.
	d.streamMtx.Lock()
	strm := d.stream
	if strm == nil {
		d.streamMtx.Unlock()
		return false
	}
	err := strm.Send(ev)
	if err != nil {
		_ = strm.CloseSend()
		d.stream = nil
		d.streamMtx.Unlock()
		return false
	}
	d.streamMtx.Unlock()
	return true
}

// runControlReader forwards guest-to-host cursor shapes from StreamInput into sess.
func (d *bridgeInputDispatcher) runControlReader(ctx context.Context, sess *display_virtual.Session) {
	// Read guest control frames until stream close or context cancellation.
	d.streamMtx.Lock()
	strm := d.stream
	d.streamMtx.Unlock()
	if strm == nil {
		return
	}
	for {
		ctrl, err := strm.Recv()
		if err != nil || ctx.Err() != nil {
			return
		}
		if cur := ctrl.GetCursor(); cur != nil {
			sess.PublishCursor(&frametrack.CursorImage{
				Width:         cur.GetWidth(),
				Height:        cur.GetHeight(),
				HotspotX:      cur.GetHotspotX(),
				HotspotY:      cur.GetHotspotY(),
				Hidden:        cur.GetHidden(),
				SystemDefault: cur.GetSystemDefault(),
				Rgba:          cur.GetRgba(),
			})
		}
	}
}

// requestKeyframe queues a non-blocking IDR request for the background pump so
// VirtualDisplaySource callers never block on vsock I/O.
func (d *bridgeInputDispatcher) requestKeyframe() {
	d.mtx.Lock()
	d.pendingIDR = true
	d.mtx.Unlock()
	select {
	case d.moveCh <- struct{}{}:
	default:
	}
}

// setBitrateKbps queues a coalesced FramePacer bitrate update asynchronously so
// FrameAck processing never blocks on StreamInput I/O.
func (d *bridgeInputDispatcher) setBitrateKbps(bitrateKbps uint32) {
	// Record the latest bitrate target and wake the background pump without blocking.
	if bitrateKbps == 0 {
		return
	}
	d.mtx.Lock()
	d.pendingBitrate = bitrateKbps
	d.mtx.Unlock()
	select {
	case d.moveCh <- struct{}{}:
	default:
	}
}

// runPointerPump drains coalesced pointer moves and encoder control signals
// over GuestBridge until ctx ends.
func (d *bridgeInputDispatcher) runPointerPump(ctx context.Context) {
	// Wake on each signal and flush pending IDR, bitrate, and latest pointer coords.
	for {
		select {
		case <-ctx.Done():
			d.streamMtx.Lock()
			if d.stream != nil {
				_ = d.stream.CloseSend()
				d.stream = nil
			}
			d.streamMtx.Unlock()
			return
		case <-d.moveCh:
			d.mtx.Lock()
			sendIDR := d.pendingIDR
			d.pendingIDR = false
			bitrate := d.pendingBitrate
			d.pendingBitrate = 0
			hasMove := d.movePending
			nx, ny := d.lastX, d.lastY
			d.movePending = false
			d.mtx.Unlock()

			if sendIDR {
				_ = d.sendStreamEvent(&guestbridge.InputStreamEvent{
					SessionId: d.sessionID,
					Payload: &guestbridge.InputStreamEvent_RequestKeyframe{
						RequestKeyframe: true,
					},
				})
			}
			if bitrate > 0 {
				_ = d.sendStreamEvent(&guestbridge.InputStreamEvent{
					SessionId: d.sessionID,
					Payload: &guestbridge.InputStreamEvent_SetBitrateKbps{
						SetBitrateKbps: bitrate,
					},
				})
			}
			if !hasMove {
				continue
			}

			// Prefer persistent StreamInput; fall back to unary InjectInput.
			if d.sendStreamEvent(&guestbridge.InputStreamEvent{
				SessionId: d.sessionID,
				Payload: &guestbridge.InputStreamEvent_PointerMove{
					PointerMove: &guestbridge.InputPointerMove{X: nx, Y: ny},
				},
			}) {
				continue
			}
			_, _ = d.client.InjectInput(ctx, &guestbridge.InjectInputRequest{
				SessionId: d.sessionID,
				Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_MOVE,
				X:         nx,
				Y:         ny,
			})
		}
	}
}

// MovePointer coalesces normalized pointer moves onto the background pump so
// rapid sweeps never block VirtualInputSink or queue stale vsock RPCs.
func (d *bridgeInputDispatcher) MovePointer(_ context.Context, x, y float64) error {
	// Record the latest normalized coordinates and wake the pump non-blockingly.
	nx := clampNormalized(x, d.width)
	ny := clampNormalized(y, d.height)
	d.mtx.Lock()
	d.lastX, d.lastY = nx, ny
	d.movePending = true
	d.mtx.Unlock()

	// Wake the coalescing pointer pump without blocking the input sink.
	select {
	case d.moveCh <- struct{}{}:
	default:
	}
	return nil
}

// SetPointerButton sends an atomic (x, y, button, pressed) event over
// StreamInput, or falls back to InjectInput for older guests.
func (d *bridgeInputDispatcher) SetPointerButton(ctx context.Context, buttonCode int32, pressed bool) error {
	// Snapshot the latest pointer position and clear pending move state.
	d.mtx.Lock()
	nx, ny := d.lastX, d.lastY
	flushMove := d.movePending
	d.movePending = false
	d.mtx.Unlock()

	// Send one atomic PointerButton frame on StreamInput (zero double-RPC).
	if d.sendStreamEvent(&guestbridge.InputStreamEvent{
		SessionId: d.sessionID,
		Payload: &guestbridge.InputStreamEvent_PointerButton{
			PointerButton: &guestbridge.InputPointerButton{
				X:       nx,
				Y:       ny,
				Button:  uint32(max(0, buttonCode)),
				Pressed: pressed,
			},
		},
	}) {
		return nil
	}

	// Legacy fallback: flush pending pointer coordinates then send unary button.
	if flushMove {
		_, _ = d.client.InjectInput(ctx, &guestbridge.InjectInputRequest{
			SessionId: d.sessionID,
			Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_MOVE,
			X:         nx,
			Y:         ny,
		})
	}
	_, err := d.client.InjectInput(ctx, &guestbridge.InjectInputRequest{
		SessionId: d.sessionID,
		Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_BUTTON,
		X:         nx,
		Y:         ny,
		Button:    uint32(max(0, buttonCode)),
		Pressed:   pressed,
	})
	return err
}

// SetKey sends a refcounted keyboard key transition over StreamInput or unary InjectInput.
func (d *bridgeInputDispatcher) SetKey(ctx context.Context, keyCode int32, pressed bool) error {
	// Look up the DOM key code and prefer the persistent StreamInput channel.
	domCode := display_virtual.LookupDOMKeycode(keyCode)
	if domCode == "" {
		return nil
	}
	if d.sendStreamEvent(&guestbridge.InputStreamEvent{
		SessionId: d.sessionID,
		Payload: &guestbridge.InputStreamEvent_Key{
			Key: &guestbridge.InputKeyEvent{
				KeyCode: domCode,
				Pressed: pressed,
			},
		},
	}) {
		return nil
	}
	_, err := d.client.InjectInput(ctx, &guestbridge.InjectInputRequest{
		SessionId: d.sessionID,
		Kind:      guestbridge.UIInputKind_UI_INPUT_KIND_KEY,
		KeyCode:   domCode,
		Pressed:   pressed,
	})
	return err
}

// clampNormalized converts pixel coordinate v in [0, dim) into [0, 1].
func clampNormalized(v float64, dim uint32) float32 {
	// Guard against zero dimensions and clamp into the unit interval.
	if dim == 0 {
		return 0
	}
	n := v / float64(dim)
	if n < 0 {
		return 0
	}
	if n > 1 {
		return 1
	}
	return float32(n)
}

// _ is a type assertion.
var _ display_virtual.InputDispatcher = (*bridgeInputDispatcher)(nil)
