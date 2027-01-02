//go:build !js || goscript

package wayland

import (
	"bytes"
	"errors"
	"image"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/plugin/wasivm/kernel"
)

// within fails the test when fn has not returned after 20 seconds, as when a
// loop holds the compositor's lock.
func within(t *testing.T, what string, fn func()) {
	// Run fn on its own goroutine, since a test cannot end one that loops.
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()

	// Wait for it.
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal(what)
	}
}

// awaitClose reads events until the compositor disconnects the client,
// returning whether a protocol error came first.
func (c *testClient) awaitClose() bool {
	// Keep reading, which lets the last events through.
	var all []byte
	chunk := make([]byte, 4096)
	for {
		n, files, err := c.conn.ReadMsg(chunk)
		for _, f := range files {
			_ = f.Close()
		}
		all = append(all, chunk[:n]...)
		if err != nil {
			return bytes.Contains(all, []byte("popup"))
		}
	}
}

// TestPopOutDisconnect checks a window popped out to a viewer goes with its
// client, ending the viewer's stream.
func TestPopOutDisconnect(t *testing.T) {
	// Map a window and open it in a viewer.
	tc := newTestCompositor(t, 160, 120)
	c := tc.connect()
	c.window(32, 32, bufRed)
	c.roundtrip()
	lists := tc.watchWindows()
	win, err := tc.comp.OpenWindow(1, image.Pt(40, 30))
	if err != nil {
		t.Fatal(err)
	}
	defer win.Close()
	tv := newTestView(t, win.Run)
	tv.awaitPixel(image.Pt(0, 0), red)

	// Disconnect the client.
	_ = c.conn.Close()
	if err := tv.awaitEnd(); !errors.Is(err, ErrWindowClosed) {
		t.Fatalf("the stream ended with %v, want %v", err, ErrWindowClosed)
	}
	awaitWindows(t, lists, "")
}

// TestPopupLoop checks a popup on itself, or on a popup of its own, is a
// protocol error and leaves the compositor serving its other clients.
func TestPopupLoop(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run("nested="+strconv.FormatBool(nested), func(t *testing.T) {
			// Make two surfaces and a positioner.
			tc := newTestCompositor(t, 160, 120)
			c := tc.connect()
			var surfaces [2]uint32
			for i := range surfaces {
				sid := c.newID()
				surfaces[i] = c.newID()
				c.request(newEvent(idCompositor, compositorCreateSurface).uint(sid))
				c.request(newEvent(idWmBase, wmBaseGetXdgSurface).uint(surfaces[i]).uint(sid))
			}
			pos := c.newID()
			c.request(newEvent(idWmBase, wmBaseCreatePositioner).uint(pos))
			c.request(newEvent(pos, positionerSetSize).int(8).int(8))

			// Close a loop of one popup, or of two.
			parent := surfaces[0]
			if nested {
				parent = surfaces[1]
				c.request(newEvent(parent, xdgSurfaceGetPopup).uint(c.newID()).uint(surfaces[0]).uint(pos))
			}
			c.request(newEvent(surfaces[0], xdgSurfaceGetPopup).uint(c.newID()).uint(parent).uint(pos))

			// The client fails, and another still maps a window.
			within(t, "the compositor did not refuse the loop", func() {
				if !c.awaitClose() {
					t.Error("disconnected without a protocol error")
				}
			})
			tc.connect().window(16, 16, bufGreen)
			tc.awaitPixel(image.Pt(cascadeStep, cascadeStep), green)
		})
	}
}

// TestUnreadEventsDisconnect checks a client that sends requests and never
// reads the events they cause is disconnected once its queue is full.
func TestUnreadEventsDisconnect(t *testing.T) {
	// Ask for more callbacks than the queue holds, without reading.
	tc := newTestCompositor(t, 160, 120)
	c := tc.connect()
	c.roundtrip()
	var batch []byte
	for range 1024 {
		batch = append(batch, newEvent(1, displaySync).uint(c.newID()).bytes()...)
	}
	sync := len(newEvent(1, displaySync).uint(0).bytes())
	var sent int
	var err error
	within(t, "the client was neither served nor disconnected", func() {
		for sent < 4*maxTestEvents && err == nil {
			var n int
			n, err = c.conn.Write(batch)
			sent += n
			for i := 0; i < len(batch); i += sync {
				copy(batch[i:], newEvent(1, displaySync).uint(c.newID()).bytes())
			}
		}
	})
	if err == nil {
		t.Fatalf("sent %d bytes of requests without reading an event and stayed connected", sent)
	}
}

// maxTestEvents is the bytes of events a client may leave unread.
const maxTestEvents = 4 << 20

// TestLayerInteractivity checks a mapped layer surface takes the keyboard when
// it becomes exclusive and returns it when it stops.
func TestLayerInteractivity(t *testing.T) {
	// Map a panel without the keyboard and a window holding it.
	tc := newTestCompositor(t, 160, 120)
	c := tc.connect()
	keyboard := c.newID()
	c.request(newEvent(idSeat, seatGetKeyboard).uint(keyboard))
	layer := c.nextID + 1
	panel := c.layerSurface(layerTop, anchorTop|anchorLeft|anchorRight, image.Pt(0, 16), 16, interactivityNone, bufRed)
	w := c.window(16, 16, bufGreen)
	m := c.await(keyboard, keyboardEnter)
	if _, s := m.uint(), m.uint(); s != w.surface {
		t.Fatalf("keyboard entered %d, want the window %d", s, w.surface)
	}

	// Each change moves the keyboard.
	for _, step := range []struct {
		interactivity, want uint32
	}{{interactivityExclusive, panel}, {interactivityNone, w.surface}} {
		c.request(newEvent(layer, layerSurfaceSetKeyboardInteractivity).uint(step.interactivity))
		c.request(newEvent(panel, surfaceCommit))
		within(t, "the keyboard stayed after the panel's interactivity changed", func() {
			m := c.await(keyboard, keyboardEnter)
			if _, s := m.uint(), m.uint(); s != step.want {
				t.Errorf("keyboard entered %d, want %d", s, step.want)
			}
		})
	}
}

// TestBufferReadBands checks a damaged area reads the same pixels through any
// stride, including past the end of the pool's file.
func TestBufferReadBands(t *testing.T) {
	// Lay out rows at strides that read in one band, in many and row by row.
	tc := newTestCompositor(t, 16, 16)
	const width, height = 7, 50
	for _, stride := range []int{4 * width, 30000, 400000} {
		pixels := make([]byte, (height-2)*stride+4*width)
		for y := range height - 1 {
			for x := range 4 * width {
				pixels[y*stride+x] = byte(3*y + 7*x)
			}
		}
		file := tc.k.NewMemfd("pool", pixels)
		b := &shmBuffer{pool: &shmPool{file: file}, width: width, height: height, stride: stride}

		// Compare an area whose last row the file lacks.
		r := image.Rect(2, 3, 6, height)
		got, err := b.read(r)
		if err != nil {
			t.Fatal(err)
		}
		for y := range r.Dy() {
			for x := range r.Dx() {
				var want [4]byte
				if at := (y+r.Min.Y)*stride + 4*(x+r.Min.X); at < len(pixels) {
					want = [4]byte{pixels[at+2], pixels[at+1], pixels[at], pixels[at+3]}
				}
				if px := got[4*(y*r.Dx()+x):][:4]; !bytes.Equal(px, want[:]) {
					t.Fatalf("stride %d: pixel %d,%d = %x, want %x", stride, x, y, px, want)
				}
			}
		}
		_ = file.Close()
	}
}

// BenchmarkBufferRead reads a narrow damaged area of 64 rows at a stride and
// at ten times the stride.
func BenchmarkBufferRead(b *testing.B) {
	for _, stride := range []int{32 << 10, 320 << 10} {
		b.Run("stride="+strconv.Itoa(stride), func(b *testing.B) {
			// Share a buffer of 64 rows.
			ctx := b.Context()
			k, err := kernel.New(ctx, testRuntime(b, ctx), &kernel.Config{Stdin: strings.NewReader("")})
			if err != nil {
				b.Fatal(err)
			}
			file := k.NewMemfd("pool", make([]byte, 64*stride))
			defer func() { _ = file.Close() }()
			buf := &shmBuffer{pool: &shmPool{file: file}, width: 64, height: 64, stride: stride}

			// Read the whole area.
			b.ReportAllocs()
			for b.Loop() {
				if _, err := buf.read(image.Rect(0, 0, 64, 64)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
