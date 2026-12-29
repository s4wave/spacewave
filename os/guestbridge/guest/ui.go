package guest

import (
	"bytes"
	"context"
	"image"
	"image/draw"
	"image/png"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	websocket "github.com/aperturerobotics/go-websocket"
	"github.com/pkg/errors"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/s4wave/spacewave/os/guestbridge"
)

const (
	// defaultMaxAccessibilityNodes bounds accessibility tree snapshots when the
	// caller leaves max_nodes unset.
	defaultMaxAccessibilityNodes uint32 = 512
	// cdpDialTimeout bounds guest-local Chromium DevTools Protocol dials.
	cdpDialTimeout = 5 * time.Second
)

// CDPConn represents one open guest-local Chromium DevTools Protocol message
// connection (WebSocket or synthetic test peer).
type CDPConn interface {
	// ReadMessage reads one raw JSON or binary CDP message from the guest target.
	ReadMessage(ctx context.Context) (data []byte, isBinary bool, err error)
	// WriteMessage writes one raw JSON or binary CDP message to the guest target.
	WriteMessage(ctx context.Context, data []byte, isBinary bool) error
	// Close closes the underlying guest-local CDP connection.
	Close() error
}

// UIBackend supplies the guest-side virtual display capture, AT-SPI2 / desktop
// accessibility tree, Chromium CDP dialer, and input dispatcher for
// GuestUIInspectionService.
type UIBackend struct {
	// Width is the logical virtual display width in pixels for input scaling.
	Width uint32
	// Height is the logical virtual display height in pixels for input scaling.
	Height uint32
	// CaptureScreen returns the current raw frame image for displayID.
	CaptureScreen func(ctx context.Context, displayID string) (image.Image, error)
	// ReadAccessibilityTree returns the raw or pre-pruned guest accessibility tree.
	ReadAccessibilityTree func(ctx context.Context, maxNodes, maxDepth uint32, includeInvisible bool) (*guestbridge.ReadAccessibilityTreeResponse, error)
	// DialCDP opens a guest-local CDP WebSocket/HTTP connection; nil uses
	// DefaultDialCDP (loopback-only WebSocket/HTTP proxy).
	DialCDP func(ctx context.Context, targetURL string) (CDPConn, error)
	// InputDispatcher receives deduplicated pointer and key transitions from
	// refcounted InjectInput, StreamInput, and ReleaseAllInput calls.
	InputDispatcher display_virtual.InputDispatcher
	// OnRequestKeyframe is invoked when a host viewer asks for an immediate IDR
	// over StreamInput.
	OnRequestKeyframe func()
	// OnSetBitrateKbps is invoked when FramePacer adjusts the CBR bitrate target
	// over StreamInput.
	OnSetBitrateKbps func(bitrateKbps uint32)
	// SubscribeCursor optionally streams RGBA8888 guest cursor shape updates
	// back to the host over StreamInput.
	SubscribeCursor func() (<-chan *guestbridge.InputCursorImage, func())
}

// uiState holds the runtime refcounted input sessions for GuestUIInspectionService.
type uiState struct {
	// backend is the configured guest UI backend.
	backend *UIBackend
	// inputSession coordinates refcounted held keys and buttons across callers.
	inputSession *display_virtual.InputSession
	// mtx guards sessions.
	mtx sync.Mutex
	// sessions maps caller session_id to its VirtualInputSink.
	sessions map[string]*display_virtual.VirtualInputSink
	// buttonMasks tracks the active DOM button bitmask per caller session_id.
	buttonMasks map[string]uint32
}

// newUIState constructs runtime UI inspection state for backend.
func newUIState(backend *UIBackend) *uiState {
	// Normalize display dimensions and initialize the refcounted input router.
	if backend == nil {
		return nil
	}
	w, h := backend.Width, backend.Height
	if w == 0 {
		w = display_virtual.DefaultWidth
	}
	if h == 0 {
		h = display_virtual.DefaultHeight
	}
	return &uiState{
		backend:      backend,
		inputSession: display_virtual.NewInputSession(context.Background(), w, h, backend.InputDispatcher),
		sessions:     make(map[string]*display_virtual.VirtualInputSink),
		buttonMasks:  make(map[string]uint32),
	}
}

// heldCounts returns the current distinct held key and button counts.
func (u *uiState) heldCounts() (int, int) {
	return u.inputSession.HeldCounts()
}

// updateButtonMask updates the active button bitmask for sessionID and returns
// the resulting mask.
func (u *uiState) updateButtonMask(sessionID string, bit uint32, pressed bool) uint32 {
	// Normalize blank session IDs and update the per-session button mask.
	if strings.TrimSpace(sessionID) == "" {
		sessionID = "default"
	}
	u.mtx.Lock()
	defer u.mtx.Unlock()
	mask := u.buttonMasks[sessionID]
	if pressed {
		mask |= bit
	} else {
		mask &^= bit
	}
	u.buttonMasks[sessionID] = mask
	return mask
}

// currentButtonMask returns the active button bitmask for sessionID.
func (u *uiState) currentButtonMask(sessionID string) uint32 {
	if strings.TrimSpace(sessionID) == "" {
		sessionID = "default"
	}
	u.mtx.Lock()
	defer u.mtx.Unlock()
	return u.buttonMasks[sessionID]
}

// getOrCreateSink returns the per-session VirtualInputSink for sessionID.
func (u *uiState) getOrCreateSink(sessionID string) *display_virtual.VirtualInputSink {
	// Normalize blank session IDs and return or allocate the viewer sink.
	if strings.TrimSpace(sessionID) == "" {
		sessionID = "default"
	}
	u.mtx.Lock()
	defer u.mtx.Unlock()
	sink, ok := u.sessions[sessionID]
	if !ok {
		sink = u.inputSession.NewInput()
		u.sessions[sessionID] = sink
	}
	return sink
}

// releaseSession releases all held keys and buttons for sessionID (or all
// sessions when sessionID is empty).
func (u *uiState) releaseSession(sessionID string) (uint32, uint32, error) {
	// Detach matching session sinks under the lock and snapshot held counts.
	beforeKeys, beforeButtons := u.inputSession.HeldCounts()
	sinks := u.detachSinks(sessionID)
	if len(sinks) == 0 {
		return 0, 0, nil
	}

	// Close every detached sink to emit explicit key and button releases.
	var err error
	for _, sink := range sinks {
		if closeErr := sink.Close(); closeErr != nil {
			err = closeErr
		}
	}
	afterKeys, afterButtons := u.inputSession.HeldCounts()
	return clampUint32(beforeKeys - afterKeys), clampUint32(beforeButtons - afterButtons), err
}

// detachSinks removes and returns the VirtualInputSinks matching sessionID (or
// all sinks when sessionID is empty).
func (u *uiState) detachSinks(sessionID string) []*display_virtual.VirtualInputSink {
	// Remove all sessions when sessionID is blank.
	u.mtx.Lock()
	defer u.mtx.Unlock()
	if strings.TrimSpace(sessionID) == "" {
		sinks := make([]*display_virtual.VirtualInputSink, 0, len(u.sessions))
		for id, sink := range u.sessions {
			sinks = append(sinks, sink)
			delete(u.sessions, id)
			delete(u.buttonMasks, id)
		}
		return sinks
	}

	// Otherwise remove only the requested session sink.
	sink, ok := u.sessions[sessionID]
	if !ok {
		return nil
	}
	delete(u.sessions, sessionID)
	delete(u.buttonMasks, sessionID)
	return []*display_virtual.VirtualInputSink{sink}
}

// CaptureRegion captures a lossless PNG of the full virtual display or the
// requested crop rectangle without base64 encoding.
func (s *Server) CaptureRegion(ctx context.Context, req *guestbridge.CaptureRegionRequest) (*guestbridge.CaptureRegionResponse, error) {
	// Verify that a UI capture backend is configured on this GuestBridge server.
	if s.ui == nil || s.ui.backend.CaptureScreen == nil {
		return nil, errors.New("guestbridge: ui capture backend is not configured")
	}

	// Capture the current frame and validate non-nil image output.
	img, err := s.ui.backend.CaptureScreen(ctx, req.GetDisplayId())
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: capture screen")
	}
	if img == nil {
		return nil, errors.New("guestbridge: capture backend returned nil image")
	}

	// Crop to req.Region when requested while preserving full frame dimensions.
	fullBounds := img.Bounds()
	fullW := clampUint32(fullBounds.Dx())
	fullH := clampUint32(fullBounds.Dy())
	targetImg := img
	if r := req.GetRegion(); r.GetWidth() > 0 || r.GetHeight() > 0 {
		cropped, err := cropImage(img, r)
		if err != nil {
			return nil, err
		}
		targetImg = cropped
	}

	// Encode raw lossless PNG bytes directly into the protobuf response.
	var buf bytes.Buffer
	if err := png.Encode(&buf, targetImg); err != nil {
		return nil, errors.Wrap(err, "guestbridge: encode lossless png")
	}
	outBounds := targetImg.Bounds()
	return &guestbridge.CaptureRegionResponse{
		PngData:          buf.Bytes(),
		Width:            clampUint32(outBounds.Dx()),
		Height:           clampUint32(outBounds.Dy()),
		FullWidth:        fullW,
		FullHeight:       fullH,
		CapturedAtUnixMs: time.Now().UnixMilli(),
	}, nil
}

// ReadAccessibilityTree returns a pruned guest accessibility tree snapshot
// enforcing max_nodes and max_depth budgets.
func (s *Server) ReadAccessibilityTree(ctx context.Context, req *guestbridge.ReadAccessibilityTreeRequest) (*guestbridge.ReadAccessibilityTreeResponse, error) {
	// Verify that an accessibility backend is configured.
	if s.ui == nil || s.ui.backend.ReadAccessibilityTree == nil {
		return nil, errors.New("guestbridge: accessibility backend is not configured")
	}
	maxNodes := req.GetMaxNodes()
	if maxNodes == 0 {
		maxNodes = defaultMaxAccessibilityNodes
	}
	maxDepth := req.GetMaxDepth()

	// Fetch the snapshot and enforce the requested node and depth caps.
	resp, err := s.ui.backend.ReadAccessibilityTree(ctx, maxNodes, maxDepth, req.GetIncludeInvisible())
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: read accessibility tree")
	}
	if resp == nil {
		return &guestbridge.ReadAccessibilityTreeResponse{Source: "at-spi2"}, nil
	}
	pruned, count, truncated := PruneAccessibilityTree(resp.GetRoot(), maxNodes, maxDepth)
	return &guestbridge.ReadAccessibilityTreeResponse{
		Root:      pruned,
		NodeCount: count,
		Truncated: resp.GetTruncated() || truncated,
		Source:    resp.GetSource(),
	}, nil
}

// TunnelCDP proxies a bidirectional Chromium DevTools Protocol stream over the
// persistent GuestBridge mux without exposing any host port.
func (s *Server) TunnelCDP(stream guestbridge.SRPCGuestUIInspectionService_TunnelCDPStream) error {
	// Require a UI inspection backend and read the initial OPEN frame.
	if s.ui == nil {
		return errors.New("guestbridge: ui inspection backend is not configured")
	}
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return errors.Wrap(err, "guestbridge: receive cdp open frame")
	}
	if first.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN {
		return errors.New("guestbridge: first cdp frame must be OPEN")
	}
	targetURL := strings.TrimSpace(first.GetTargetUrl())
	if _, err := guestbridge.ValidateCDPTargetURL(targetURL); err != nil {
		_ = stream.Send(&guestbridge.CDPFrame{
			Kind:         guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}

	// Dial the guest-local CDP target using the configured or default loopback dialer.
	dialFn := s.ui.backend.DialCDP
	if dialFn == nil {
		dialFn = DefaultDialCDP
	}
	conn, err := dialFn(ctx, targetURL)
	if err != nil {
		_ = stream.Send(&guestbridge.CDPFrame{
			Kind:         guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR,
			ErrorMessage: err.Error(),
		})
		return err
	}
	defer conn.Close()

	// Confirm the CDP tunnel is ready before pumping bidirectional messages.
	var sendMtx sync.Mutex
	sendFrame := func(frame *guestbridge.CDPFrame) error {
		sendMtx.Lock()
		defer sendMtx.Unlock()
		return stream.Send(frame)
	}
	if err := sendFrame(&guestbridge.CDPFrame{
		Kind: guestbridge.CDPFrameKind_CDP_FRAME_KIND_READY,
	}); err != nil {
		return err
	}

	// Pump CDP messages from the guest Chromium target back to the host stream.
	readDone := make(chan error, 1)
	go func() {
		for {
			data, isBinary, readErr := conn.ReadMessage(ctx)
			if readErr != nil {
				readDone <- readErr
				return
			}
			if verr := guestbridge.ValidateCDPFramePayload(data); verr != nil {
				readDone <- verr
				return
			}
			if err := sendFrame(&guestbridge.CDPFrame{
				Kind:     guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA,
				Payload:  slices.Clone(data),
				IsBinary: isBinary,
			}); err != nil {
				readDone <- err
				return
			}
		}
	}()

	// Pump host CDP commands into the guest target until CLOSE, EOF, or invalid frame.
	writeDone := make(chan error, 1)
	go func() {
		for {
			frame, recvErr := stream.Recv()
			if recvErr != nil {
				writeDone <- recvErr
				return
			}
			switch frame.GetKind() {
			case guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA:
				if verr := guestbridge.ValidateCDPFramePayload(frame.GetPayload()); verr != nil {
					writeDone <- verr
					return
				}
				if err := conn.WriteMessage(ctx, frame.GetPayload(), frame.GetIsBinary()); err != nil {
					writeDone <- err
					return
				}
			case guestbridge.CDPFrameKind_CDP_FRAME_KIND_CLOSE:
				writeDone <- io.EOF
				return
			default:
				writeDone <- errors.Errorf("guestbridge: unexpected cdp frame kind %s", frame.GetKind().String())
				return
			}
		}
	}()

	// Tear down the guest CDP connection when either half finishes.
	select {
	case readErr := <-readDone:
		_ = conn.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) && ctx.Err() == nil {
			_ = sendFrame(&guestbridge.CDPFrame{
				Kind:         guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR,
				ErrorMessage: readErr.Error(),
			})
		}
		return sendFrame(&guestbridge.CDPFrame{Kind: guestbridge.CDPFrameKind_CDP_FRAME_KIND_CLOSE})
	case writeErr := <-writeDone:
		_ = conn.Close()
		<-readDone
		if writeErr != nil && !errors.Is(writeErr, io.EOF) && ctx.Err() == nil {
			_ = sendFrame(&guestbridge.CDPFrame{
				Kind:         guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR,
				ErrorMessage: writeErr.Error(),
			})
			return writeErr
		}
		return sendFrame(&guestbridge.CDPFrame{Kind: guestbridge.CDPFrameKind_CDP_FRAME_KIND_CLOSE})
	case <-ctx.Done():
		_ = conn.Close()
		<-readDone
		<-writeDone
		return ctx.Err()
	}
}

// InjectInput dispatches one verified pointer or keyboard input event through
// the guest's refcounted VirtualInputSink.
func (s *Server) InjectInput(ctx context.Context, req *guestbridge.InjectInputRequest) (*guestbridge.InjectInputResponse, error) {
	// Validate the backend and resolve the per-session VirtualInputSink.
	if s.ui == nil {
		return nil, errors.New("guestbridge: ui input backend is not configured")
	}
	sink := s.ui.getOrCreateSink(req.GetSessionId())

	// Translate the typed GuestBridge input request into frametrack.Input.
	var event *frametrack.Input
	switch req.GetKind() {
	case guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_MOVE:
		event = &frametrack.Input{
			Event: &frametrack.Input_Pointer{
				Pointer: &frametrack.PointerInput{
					X:       req.GetX(),
					Y:       req.GetY(),
					Buttons: s.ui.currentButtonMask(req.GetSessionId()),
				},
			},
		}
	case guestbridge.UIInputKind_UI_INPUT_KIND_POINTER_BUTTON:
		bit, ok := buttonCodeToMask(req.GetButton())
		if !ok {
			return nil, errors.Errorf("guestbridge: unsupported pointer button code 0x%x", req.GetButton())
		}
		buttons := s.ui.updateButtonMask(req.GetSessionId(), bit, req.GetPressed())
		event = &frametrack.Input{
			Event: &frametrack.Input_Pointer{
				Pointer: &frametrack.PointerInput{
					X:       req.GetX(),
					Y:       req.GetY(),
					Buttons: buttons,
				},
			},
		}
	case guestbridge.UIInputKind_UI_INPUT_KIND_KEY:
		if strings.TrimSpace(req.GetKeyCode()) == "" {
			return nil, errors.New("guestbridge: key_code is required for key input")
		}
		event = &frametrack.Input{
			Event: &frametrack.Input_Key{
				Key: &frametrack.KeyInput{
					Code:    req.GetKeyCode(),
					Key:     req.GetKey(),
					Pressed: req.GetPressed(),
				},
			},
		}
	default:
		return nil, errors.New("guestbridge: unsupported ui input kind")
	}

	// Validate and apply the event, returning the current refcounted held counts.
	if err := event.Validate(); err != nil {
		return nil, err
	}
	if err := sink.Send(ctx, event); err != nil {
		return nil, err
	}
	heldKeys, heldButtons := s.ui.heldCounts()
	return &guestbridge.InjectInputResponse{
		Accepted:    true,
		HeldKeys:    clampUint32(heldKeys),
		HeldButtons: clampUint32(heldButtons),
	}, nil
}

// ReleaseAllInput releases every held key and pointer button for the requested
// session (or all sessions when session_id is empty).
func (s *Server) ReleaseAllInput(_ context.Context, req *guestbridge.ReleaseAllInputRequest) (*guestbridge.ReleaseAllInputResponse, error) {
	if s.ui == nil {
		return nil, errors.New("guestbridge: ui input backend is not configured")
	}
	releasedKeys, releasedButtons, err := s.ui.releaseSession(req.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &guestbridge.ReleaseAllInputResponse{
		ReleasedKeys:    releasedKeys,
		ReleasedButtons: releasedButtons,
	}, nil
}

// StreamInput processes a persistent bidirectional stream of atomic pointer,
// keyboard, and encoder control events while optionally streaming guest cursor
// bitmaps back to the host. Every session seen on the stream has its held keys
// and buttons released automatically on stream close.
func (s *Server) StreamInput(stream guestbridge.SRPCGuestUIInspectionService_StreamInputStream) error {
	// Require an initialized guest UI backend.
	if s.ui == nil {
		return errors.New("guestbridge: ui input backend is not configured")
	}

	// Start guest-to-host cursor forwarding when the backend provides a cursor feed.
	ctx := stream.Context()
	var cursorWG sync.WaitGroup
	var unsubCursor func()
	if s.ui.backend != nil && s.ui.backend.SubscribeCursor != nil {
		ch, unsub := s.ui.backend.SubscribeCursor()
		unsubCursor = unsub
		cursorWG.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case cur, ok := <-ch:
					if !ok {
						return
					}
					if cur == nil {
						continue
					}
					if err := stream.Send(&guestbridge.InputStreamControl{
						Payload: &guestbridge.InputStreamControl_Cursor{Cursor: cur},
					}); err != nil {
						return
					}
				}
			}
		})
	}

	// Track every session touched by this stream so disconnect releases held keys.
	seenSessions := make(map[string]struct{})
	defer func() {
		if unsubCursor != nil {
			unsubCursor()
		}
		cursorWG.Wait()
		for sid := range seenSessions {
			_, _, _ = s.ui.releaseSession(sid)
		}
	}()

	// Receive and dispatch atomic input and encoder control frames until EOF,
	// caching the active session sink and reusing input containers per stream.
	var (
		cachedSID     string
		cachedSink    *display_virtual.VirtualInputSink
		cachedButtons uint32
		reusedInput   frametrack.Input
		reusedPtr     frametrack.Input_Pointer
		reusedPtrVal  frametrack.PointerInput
		reusedKey     frametrack.Input_Key
		reusedKeyVal  frametrack.KeyInput
	)
	reusedPtr.Pointer = &reusedPtrVal
	reusedKey.Key = &reusedKeyVal

	// Read frames until stream EOF or cancellation, reusing the cached session sink.
	for {
		ev, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		sid := ev.GetSessionId()
		if sid == "" {
			sid = "default"
		} else if sid != cachedSID {
			sid = strings.TrimSpace(sid)
			if sid == "" {
				sid = "default"
			}
		}
		if sid != cachedSID || cachedSink == nil {
			seenSessions[sid] = struct{}{}
			cachedSID = sid
			cachedSink = s.ui.getOrCreateSink(sid)
			cachedButtons = s.ui.currentButtonMask(sid)
		}
		if err := s.applyStreamInputEvent(
			ctx, sid, cachedSink, &cachedButtons, &reusedInput, &reusedPtr, &reusedKey, ev,
		); err != nil {
			return err
		}
		if ev.GetReleaseAll() {
			cachedSink = nil
			cachedButtons = 0
		}
	}
}

// applyStreamInputEvent applies one decoded InputStreamEvent to the guest UI backend.
func (s *Server) applyStreamInputEvent(
	ctx context.Context,
	sid string,
	sink *display_virtual.VirtualInputSink,
	buttons *uint32,
	reusedInput *frametrack.Input,
	reusedPtr *frametrack.Input_Pointer,
	reusedKey *frametrack.Input_Key,
	ev *guestbridge.InputStreamEvent,
) error {
	// Handle encoder control and session release frames before input events.
	switch p := ev.GetPayload().(type) {
	case *guestbridge.InputStreamEvent_ReleaseAll:
		if p.ReleaseAll {
			_, _, err := s.ui.releaseSession(sid)
			return err
		}
		return nil
	case *guestbridge.InputStreamEvent_RequestKeyframe:
		if p.RequestKeyframe && s.ui.backend != nil && s.ui.backend.OnRequestKeyframe != nil {
			s.ui.backend.OnRequestKeyframe()
		}
		return nil
	case *guestbridge.InputStreamEvent_SetBitrateKbps:
		if p.SetBitrateKbps > 0 && s.ui.backend != nil && s.ui.backend.OnSetBitrateKbps != nil {
			s.ui.backend.OnSetBitrateKbps(p.SetBitrateKbps)
		}
		return nil
	}

	// Populate the reusable frametrack.Input container with zero per-event heap alloc.
	switch p := ev.GetPayload().(type) {
	case *guestbridge.InputStreamEvent_PointerMove:
		if p.PointerMove == nil {
			return nil
		}
		reusedPtr.Pointer.X = p.PointerMove.GetX()
		reusedPtr.Pointer.Y = p.PointerMove.GetY()
		reusedPtr.Pointer.Buttons = *buttons
		reusedInput.Event = reusedPtr
	case *guestbridge.InputStreamEvent_PointerButton:
		if p.PointerButton == nil {
			return nil
		}
		bit, ok := buttonCodeToMask(p.PointerButton.GetButton())
		if !ok {
			return errors.Errorf("guestbridge: unsupported pointer button code 0x%x", p.PointerButton.GetButton())
		}
		*buttons = s.ui.updateButtonMask(sid, bit, p.PointerButton.GetPressed())
		reusedPtr.Pointer.X = p.PointerButton.GetX()
		reusedPtr.Pointer.Y = p.PointerButton.GetY()
		reusedPtr.Pointer.Buttons = *buttons
		reusedInput.Event = reusedPtr
	case *guestbridge.InputStreamEvent_Key:
		if p.Key == nil || strings.TrimSpace(p.Key.GetKeyCode()) == "" {
			return nil
		}
		reusedKey.Key.Code = p.Key.GetKeyCode()
		reusedKey.Key.Key = p.Key.GetKey()
		reusedKey.Key.Pressed = p.Key.GetPressed()
		reusedInput.Event = reusedKey
	default:
		return nil
	}

	// Validate and dispatch the event through the cached VirtualInputSink.
	if err := reusedInput.Validate(); err != nil {
		return err
	}
	return sink.Send(ctx, reusedInput)
}

// PruneAccessibilityTree copies root up to maxNodes total nodes and maxDepth
// depth, returning the pruned root, included node count, and truncation flag.
func PruneAccessibilityTree(root *guestbridge.AccessibilityNode, maxNodes, maxDepth uint32) (*guestbridge.AccessibilityNode, uint32, bool) {
	// Return early on nil input and apply default cap when maxNodes is zero.
	if root == nil {
		return nil, 0, false
	}
	if maxNodes == 0 {
		maxNodes = defaultMaxAccessibilityNodes
	}

	// Traverse pre-order until maxNodes or maxDepth is reached.
	var count uint32
	var truncated bool
	var cloneNode func(node *guestbridge.AccessibilityNode, depth uint32) *guestbridge.AccessibilityNode
	cloneNode = func(node *guestbridge.AccessibilityNode, depth uint32) *guestbridge.AccessibilityNode {
		// Stop cloning once the node budget is exhausted.
		if node == nil {
			return nil
		}
		if count >= maxNodes {
			truncated = true
			return nil
		}
		count++
		out := &guestbridge.AccessibilityNode{
			Id:          node.GetId(),
			Role:        node.GetRole(),
			Name:        node.GetName(),
			Description: node.GetDescription(),
			Value:       node.GetValue(),
			Bounds:      node.GetBounds().CloneVT(),
			States:      slices.Clone(node.GetStates()),
		}

		// Prune children when maxDepth is reached or budget runs out.
		if maxDepth > 0 && depth >= maxDepth {
			if len(node.GetChildren()) > 0 {
				truncated = true
			}
			return out
		}
		for _, child := range node.GetChildren() {
			if count >= maxNodes {
				truncated = true
				break
			}
			if cloned := cloneNode(child, depth+1); cloned != nil {
				out.Children = append(out.Children, cloned)
			}
		}
		return out
	}
	return cloneNode(root, 1), count, truncated
}

// newCDPHTTPClient returns a bounded HTTP client that refuses all redirects so
// a guest-local loopback target cannot redirect CDP dials off loopback.
func newCDPHTTPClient() *http.Client {
	return &http.Client{
		Timeout: cdpDialTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("guestbridge: cdp redirects are forbidden")
		},
	}
}

// DefaultDialCDP dials a guest-local loopback Chromium DevTools Protocol
// WebSocket or HTTP endpoint, refusing non-loopback addresses, invalid ports,
// and HTTP redirects.
func DefaultDialCDP(ctx context.Context, targetURL string) (CDPConn, error) {
	// Validate that the target stays strictly on guest loopback with a valid port.
	parsed, err := guestbridge.ValidateCDPTargetURL(targetURL)
	if err != nil {
		return nil, err
	}

	// Support direct WebSocket CDP sessions and one-shot HTTP /json queries.
	switch parsed.Scheme {
	case "ws", "wss":
		dialCtx, cancel := context.WithTimeout(ctx, cdpDialTimeout)
		defer cancel()
		conn, resp, err := websocket.Dial(dialCtx, parsed.String(), &websocket.DialOptions{
			HTTPClient: newCDPHTTPClient(),
		})
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err != nil {
			return nil, errors.Wrap(err, "guestbridge: dial cdp websocket")
		}

		// Accept replies as large as a tunnel frame carries. The default limit of
		// 32 KiB ends the connection at the first screenshot.
		conn.SetReadLimit(guestbridge.MaxCDPChunkBytes)
		return &wsCDPConn{conn: conn}, nil
	case "http", "https":
		return &httpCDPConn{targetURL: parsed.String(), client: newCDPHTTPClient()}, nil
	default:
		return nil, errors.Errorf("guestbridge: unsupported cdp scheme %q", parsed.Scheme)
	}
}

// wsCDPConn adapts go-websocket.Conn to CDPConn.
type wsCDPConn struct {
	// conn is the guest-local WebSocket connection.
	conn *websocket.Conn
}

// ReadMessage reads one WebSocket message from the guest CDP server.
func (w *wsCDPConn) ReadMessage(ctx context.Context) ([]byte, bool, error) {
	msgType, data, err := w.conn.Read(ctx)
	if err != nil {
		return nil, false, err
	}
	return data, msgType == websocket.MessageBinary, nil
}

// WriteMessage writes one WebSocket message to the guest CDP server.
func (w *wsCDPConn) WriteMessage(ctx context.Context, data []byte, isBinary bool) error {
	msgType := websocket.MessageText
	if isBinary {
		msgType = websocket.MessageBinary
	}
	return w.conn.Write(ctx, msgType, data)
}

// Close closes the underlying WebSocket connection.
func (w *wsCDPConn) Close() error {
	return w.conn.Close(websocket.StatusNormalClosure, "cdp tunnel closed")
}

// httpCDPConn proxies request/response HTTP CDP discovery calls (such as
// /json/version) over the bidirectional CDP tunnel.
type httpCDPConn struct {
	// targetURL is the guest-local HTTP endpoint.
	targetURL string
	// client executes bounded guest-local HTTP requests.
	client *http.Client
	// respCh delivers HTTP response bodies to ReadMessage.
	respCh chan []byte
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
	// closed signals ReadMessage to return io.EOF.
	closed chan struct{}
}

// init initializes channels lazily for httpCDPConn.
func (h *httpCDPConn) init() {
	if h.respCh == nil {
		h.respCh = make(chan []byte, 4)
	}
	if h.closed == nil {
		h.closed = make(chan struct{})
	}
}

// ReadMessage returns the next HTTP response body or io.EOF on close.
func (h *httpCDPConn) ReadMessage(ctx context.Context) ([]byte, bool, error) {
	h.init()
	select {
	case data := <-h.respCh:
		return data, false, nil
	case <-h.closed:
		return nil, false, io.EOF
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

// WriteMessage executes an HTTP GET (empty payload) or POST (non-empty payload)
// against targetURL and queues the raw body for ReadMessage.
func (h *httpCDPConn) WriteMessage(ctx context.Context, data []byte, _ bool) error {
	// Build the guest-local HTTP GET or POST request.
	h.init()
	method := http.MethodGet
	var body io.Reader
	if len(data) > 0 {
		method = http.MethodPost
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.targetURL, body)
	if err != nil {
		return err
	}

	// Execute the request and read the bounded response body.
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}

	// Enqueue the response body for the tunnel reader.
	select {
	case h.respCh <- out:
		return nil
	case <-h.closed:
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close closes the HTTP CDP proxy.
func (h *httpCDPConn) Close() error {
	h.init()
	h.closeOnce.Do(func() { close(h.closed) })
	return nil
}

// cropImage extracts the requested Rect from img, failing when the rectangle
// lies outside img's bounds.
func cropImage(img image.Image, r *guestbridge.Rect) (image.Image, error) {
	// Resolve origin and size defaults relative to img.Bounds().Min.
	b := img.Bounds()
	x0 := b.Min.X + int(r.GetX())
	y0 := b.Min.Y + int(r.GetY())
	w := int(r.GetWidth())
	h := int(r.GetHeight())
	if w <= 0 {
		w = b.Max.X - x0
	}
	if h <= 0 {
		h = b.Max.Y - y0
	}

	// Clamp to display bounds and copy cropped pixels into a clean NRGBA image.
	rect := image.Rect(x0, y0, x0+w, y0+h).Intersect(b)
	if rect.Empty() {
		return nil, errors.New("guestbridge: capture region is outside display bounds")
	}
	dst := image.NewNRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	draw.Draw(dst, dst.Bounds(), img, rect.Min, draw.Src)
	return dst, nil
}

// buttonCodeToMask maps Linux evdev button codes (0x110..0x114) or DOM button
// indices (0..4) to the DOM PointerEvent button bitmask.
func buttonCodeToMask(code uint32) (uint32, bool) {
	if code >= 0x110 && code <= 0x114 {
		return 1 << (code - 0x110), true
	}
	if code <= 4 {
		return 1 << code, true
	}
	return 0, false
}

// clampUint32 converts an int to uint32 without overflow or underflow.
func clampUint32(n int) uint32 {
	if n <= 0 {
		return 0
	}
	if uint64(n) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

// _ is a type assertion.
var _ guestbridge.SRPCGuestUIInspectionServiceServer = (*Server)(nil)
