package guest

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/fastjson"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/os/guestbridge"
)

const (
	// cdpListTimeout bounds the guest-local Chromium DevTools target probe.
	cdpListTimeout = 250 * time.Millisecond
	// defaultCDPListURL is the loopback Chromium remote debugging target list.
	defaultCDPListURL = "http://127.0.0.1:9222/json/list"
)

// liveUIBackend provides a live guest UI inspection and input backend using
// headless Wayland tools (grim, wlrctl) when available and an interactive
// virtual framebuffer canvas fallback for minimal Spacewave OS guests.
type liveUIBackend struct {
	// width is the logical virtual display width in pixels.
	width uint32
	// height is the logical virtual display height in pixels.
	height uint32
	// grimPath caches the resolved grim Wayland screenshot binary, if any.
	grimPath string
	// wlrctlPath caches the resolved wlrctl Wayland input binary, if any.
	wlrctlPath string

	// mtx guards pointerX, pointerY, buttons, keysDown, and inputSeq.
	mtx sync.Mutex
	// pointerX is the most recent logical pointer X coordinate.
	pointerX int
	// pointerY is the most recent logical pointer Y coordinate.
	pointerY int
	// buttons tracks the active pointer button mask.
	buttons map[int32]bool
	// keysDown tracks currently held keyboard scancodes.
	keysDown map[int32]bool
	// inputSeq increments on every pointer or key event.
	inputSeq uint64
}

// NewLiveUIBackend constructs a guest UIBackend wired to the headless Wayland
// compositor when present, falling back to an interactive software canvas so
// CaptureRegion, InjectInput, and ReadAccessibilityTree always respond live.
func NewLiveUIBackend(width, height uint32) *UIBackend {
	// Normalize logical display dimensions and probe optional Wayland helpers.
	if width == 0 {
		width = display_virtual.DefaultWidth
	}
	if height == 0 {
		height = display_virtual.DefaultHeight
	}
	grimPath, _ := exec.LookPath("grim")
	wlrctlPath, _ := exec.LookPath("wlrctl")
	live := &liveUIBackend{
		width:      width,
		height:     height,
		grimPath:   grimPath,
		wlrctlPath: wlrctlPath,
		pointerX:   int(width / 2),
		pointerY:   int(height / 2),
		buttons:    make(map[int32]bool),
		keysDown:   make(map[int32]bool),
	}
	return &UIBackend{
		Width:                 width,
		Height:                height,
		CaptureScreen:         live.captureScreen,
		ReadAccessibilityTree: live.readAccessibilityTree,
		InputDispatcher:       live,
	}
}

// captureScreen captures the active Wayland compositor via grim when available,
// or renders an interactive status canvas showing live pointer and input state.
func (b *liveUIBackend) captureScreen(ctx context.Context, _ string) (image.Image, error) {
	// Prefer a real Wayland compositor screenshot when WAYLAND_DISPLAY and grim exist.
	if b.grimPath != "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		cmd := exec.CommandContext(ctx, b.grimPath, "-t", "png", "-") //nolint:gosec // resolved executable on PATH
		if data, err := cmd.Output(); err == nil && len(data) > 0 {
			if img, decErr := png.Decode(bytes.NewReader(data)); decErr == nil {
				return img, nil
			}
		}
	}

	// Render an interactive RGBA canvas reflecting live pointer and key state.
	b.mtx.Lock()
	px, py := b.pointerX, b.pointerY
	pressedButtons := len(b.buttons)
	heldKeys := len(b.keysDown)
	seq := b.inputSeq
	b.mtx.Unlock()

	// Allocate and fill the dark virtual display background.
	w, h := int(b.width), int(b.height)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 18, G: 22, B: 30, A: 255}
	for off := 0; off < len(img.Pix); off += 4 {
		img.Pix[off] = bg.R
		img.Pix[off+1] = bg.G
		img.Pix[off+2] = bg.B
		img.Pix[off+3] = bg.A
	}

	// Draw a top status bar that shifts hue on key presses and input ticks.
	barColor := color.RGBA{
		R: uint8(42 + (seq*7)%40),
		G: uint8(110 + min(heldKeys*30, 120)),
		B: uint8(190 + min(pressedButtons*30, 60)),
		A: 255,
	}
	barH := min(28, h)
	for y := range barH {
		for x := range w {
			img.SetRGBA(x, y, barColor)
		}
	}

	// Draw a crisp cursor crosshair at the live pointer coordinates.
	cursorColor := color.RGBA{R: 245, G: 248, B: 255, A: 255}
	if pressedButtons > 0 {
		cursorColor = color.RGBA{R: 88, G: 220, B: 140, A: 255}
	}
	for d := -10; d <= 10; d++ {
		if x := px + d; x >= 0 && x < w && py >= 0 && py < h {
			img.SetRGBA(x, py, cursorColor)
		}
		if y := py + d; y >= 0 && y < h && px >= 0 && px < w {
			img.SetRGBA(px, y, cursorColor)
		}
	}
	return img, nil
}

// readAccessibilityTree reports live Chromium CDP targets when reachable on
// loopback alongside the Spacewave OS desktop root node.
func (b *liveUIBackend) readAccessibilityTree(
	ctx context.Context,
	_, _ uint32,
	_ bool,
) (*guestbridge.ReadAccessibilityTreeResponse, error) {
	// Snapshot live input state for the desktop root node.
	b.mtx.Lock()
	px, py := b.pointerX, b.pointerY
	seq := b.inputSeq
	b.mtx.Unlock()

	// Probe loopback Chromium DevTools Protocol targets when running.
	var children []*guestbridge.AccessibilityNode
	probeCtx, cancel := context.WithTimeout(ctx, cdpListTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, defaultCDPListURL, nil)
	if err == nil {
		if resp, doErr := http.DefaultClient.Do(req); doErr == nil {
			defer resp.Body.Close()
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(resp.Body)
			if val, parseErr := fastjson.ParseBytes(buf.Bytes()); parseErr == nil {
				if arr, arrErr := val.Array(); arrErr == nil {
					for i, item := range arr {
						title := string(item.GetStringBytes("title"))
						urlStr := string(item.GetStringBytes("url"))
						if title == "" {
							title = urlStr
						}
						children = append(children, &guestbridge.AccessibilityNode{
							Id:     "cdp-" + strconv.Itoa(i),
							Role:   "document",
							Name:   title,
							Value:  urlStr,
							States: []string{"visible"},
						})
					}
				}
			}
		}
	}

	return &guestbridge.ReadAccessibilityTreeResponse{
		Root: &guestbridge.AccessibilityNode{
			Id:     "desktop-root",
			Role:   "desktop",
			Name:   "Spacewave OS Virtual Desktop",
			Value:  "pointer=" + strconv.Itoa(px) + "," + strconv.Itoa(py) + " seq=" + strconv.FormatUint(seq, 10),
			States: []string{"visible"},
			Bounds: &guestbridge.Rect{
				Width:  b.width,
				Height: b.height,
			},
			Children: children,
		},
	}, nil
}

// MovePointer updates the live cursor coordinates and forwards to wlrctl when present.
func (b *liveUIBackend) MovePointer(ctx context.Context, x, y float64) error {
	// Clamp coordinates to the virtual display bounds.
	px := max(0, min(int(b.width)-1, int(x)))
	py := max(0, min(int(b.height)-1, int(y)))
	b.mtx.Lock()
	dx, dy := px-b.pointerX, py-b.pointerY
	b.pointerX, b.pointerY = px, py
	b.inputSeq++
	b.mtx.Unlock()

	// Forward relative pointer motion to wlrctl when running under Wayland.
	if b.wlrctlPath != "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" && (dx != 0 || dy != 0) {
		_ = exec.CommandContext(ctx, b.wlrctlPath, "pointer", "move", strconv.Itoa(dx), strconv.Itoa(dy)).Run() //nolint:gosec // resolved executable
	}
	return nil
}

// SetPointerButton updates button press state and forwards clicks when wlrctl is present.
func (b *liveUIBackend) SetPointerButton(ctx context.Context, buttonCode int32, pressed bool) error {
	// Track held button state for canvas cursor feedback.
	b.mtx.Lock()
	if pressed {
		b.buttons[buttonCode] = true
	} else {
		delete(b.buttons, buttonCode)
	}
	b.inputSeq++
	b.mtx.Unlock()

	// Forward button clicks to wlrctl when running under Wayland.
	if b.wlrctlPath != "" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" && pressed {
		btnName := "left"
		switch buttonCode {
		case 273:
			btnName = "right"
		case 274:
			btnName = "middle"
		}
		_ = exec.CommandContext(ctx, b.wlrctlPath, "pointer", "click", btnName).Run() //nolint:gosec // resolved executable
	}
	return nil
}

// SetKey records held key state so CaptureRegion reflects interactive keyboard input.
func (b *liveUIBackend) SetKey(_ context.Context, keyCode int32, pressed bool) error {
	// Update the held key map and advance the input sequence counter.
	b.mtx.Lock()
	if pressed {
		b.keysDown[keyCode] = true
	} else {
		delete(b.keysDown, keyCode)
	}
	b.inputSeq++
	b.mtx.Unlock()
	return nil
}

// _ is a type assertion.
var _ display_virtual.InputDispatcher = (*liveUIBackend)(nil)
