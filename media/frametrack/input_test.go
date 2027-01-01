package frametrack

import (
	"context"
	"errors"
	"math"
	"net"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/track"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	"github.com/sirupsen/logrus"
)

// TestInputValidate checks every Input event variant accepted and rejected on a
// display control stream.
func TestInputValidate(t *testing.T) {
	valid := []*Input{
		{Event: &Input_Pointer{Pointer: &PointerInput{X: 0.5, Y: 0.5}}},
		{Event: &Input_Key{Key: &KeyInput{Code: "KeyA", Key: "a", Pressed: true}}},
		{Event: &Input_Ack{Ack: &FrameAck{GroupSequence: 1, FrameSequence: 2, ViewerWaitUs: 500}}},
		{Event: &Input_Resize{Resize: &DisplayResize{Width: 1280, Height: 720, ScaleMilli: 2000}}},
		{Event: &Input_Scroll{Scroll: &ScrollInput{DeltaX: -12.5, DeltaY: 64}}},
	}
	for i, in := range valid {
		if err := in.Validate(); err != nil {
			t.Fatalf("valid[%d] failed Validate: %v", i, err)
		}
	}

	invalid := []*Input{
		{},
		{Event: &Input_Pointer{Pointer: &PointerInput{X: 1.5, Y: 0.5}}},
		{Event: &Input_Key{Key: &KeyInput{}}},
		{Event: &Input_Ack{Ack: nil}},
		{Event: &Input_Resize{Resize: &DisplayResize{Width: 0, Height: 720}}},
		{Event: &Input_Scroll{Scroll: nil}},
		{Event: &Input_Scroll{Scroll: &ScrollInput{DeltaY: float32(math.NaN())}}},
		{Event: &Input_Scroll{Scroll: &ScrollInput{DeltaX: float32(math.Inf(1))}}},
		{Event: &Input_Scroll{Scroll: &ScrollInput{DeltaY: 10001}}},
	}
	for i, in := range invalid {
		if err := in.Validate(); err == nil {
			t.Fatalf("invalid[%d] unexpectedly passed Validate", i)
		}
	}
}

// TestServeInputWithEventsMultiplex verifies that ServeInputWithEvents streams
// both CursorImage and AudioFrame FrameEvents over the control stream while
// receiving ScrollInput in the opposite direction.
func TestServeInputWithEventsMultiplex(t *testing.T) {
	serverConn, clientConn := net.Pipe()
	defer func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	}()

	cursorCh := make(chan *CursorImage, 1)
	audioCh := make(chan *AudioFrame, 1)
	gotScroll := make(chan *ScrollInput, 1)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	handler := ServeInputWithEvents(
		logrus.NewEntry(logrus.New()),
		ObserveInput(func(in *Input) {
			if sc := in.GetScroll(); sc != nil {
				gotScroll <- sc
			}
		}),
		func() (<-chan *CursorImage, func()) { return cursorCh, func() {} },
		func() (<-chan *AudioFrame, func()) { return audioCh, func() {} },
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(ctx, serverConn)
	}()

	// Send one scroll input from client to server.
	if err := WriteInput(clientConn, &Input{
		Event: &Input_Scroll{Scroll: &ScrollInput{DeltaX: 4, DeltaY: -32}},
	}); err != nil {
		t.Fatalf("WriteInput(scroll): %v", err)
	}
	select {
	case sc := <-gotScroll:
		if sc.GetDeltaX() != 4 || sc.GetDeltaY() != -32 {
			t.Fatalf("unexpected scroll received: %+v", sc)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for scroll input")
	}

	// Publish one cursor and one audio frame from server to client.
	cursorCh <- &CursorImage{Width: 1, Height: 1, Rgba: []byte{255, 0, 0, 255}}
	audioCh <- &AudioFrame{SampleRate: 48000, Channels: 2, PcmS16Le: []byte{1, 2, 3, 4}}

	clientSess := stream_packet.NewSession(clientConn, track.MaxControlMessageSize)
	seenCursor := false
	seenAudio := false
	for range 2 {
		ev := new(FrameEvent)
		if err := clientSess.RecvMsg(ev); err != nil {
			t.Fatalf("RecvMsg(FrameEvent): %v", err)
		}
		switch s := ev.GetState().(type) {
		case *FrameEvent_Cursor:
			seenCursor = s.Cursor.GetWidth() == 1
		case *FrameEvent_Audio:
			seenAudio = s.Audio.GetSampleRate() == 48000 && s.Audio.GetChannels() == 2 && len(s.Audio.GetPcmS16Le()) == 4
		default:
			t.Fatalf("unexpected FrameEvent state: %T", s)
		}
	}
	if !seenCursor || !seenAudio {
		t.Fatalf("expected both cursor (%v) and audio (%v) events", seenCursor, seenAudio)
	}

	cancel()
	_ = clientConn.Close()
	<-done
}

// failingSink refuses every input and records that it was closed.
type failingSink struct {
	// closed is closed with the sink.
	closed chan struct{}
}

// Send refuses the input.
func (s *failingSink) Send(context.Context, *Input) error {
	return errors.New("lease revoked")
}

// Close records that the viewer's held input was released.
func (s *failingSink) Close() error {
	close(s.closed)
	return nil
}

// TestServeInputReleasesStalledViewer ends the input of a viewer that reads no
// events. Its held input must be released although an event is still on its way.
func TestServeInputReleasesStalledViewer(t *testing.T) {
	// Have a cursor wait for a viewer that never reads it.
	serverConn, clientConn := net.Pipe()
	defer clientConn.Close()
	cursors := make(chan *CursorImage)
	sink := &failingSink{closed: make(chan struct{})}
	handler := ServeInputWithCursor(
		logrus.NewEntry(logrus.New()),
		func() InputSink { return sink },
		func() (<-chan *CursorImage, func()) { return cursors, func() {} },
	)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(t.Context(), serverConn)
	}()
	cursors <- &CursorImage{Width: 1, Height: 1, Rgba: []byte{255, 0, 0, 255}}

	// Send one input, which the sink refuses.
	if err := WriteInput(clientConn, &Input{
		Event: &Input_Scroll{Scroll: &ScrollInput{DeltaX: 4, DeltaY: -32}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, ended := range []chan struct{}{sink.closed, done} {
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the viewer's input is held while it reads no events")
		}
	}
}
