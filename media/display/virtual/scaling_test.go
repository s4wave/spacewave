package virtual_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
)

// noopDispatcher implements virtual.InputDispatcher with zero allocations.
type noopDispatcher struct{}

// MovePointer discards pointer coordinates without allocating.
func (noopDispatcher) MovePointer(context.Context, float64, float64) error { return nil }

// SetPointerButton discards pointer button transitions without allocating.
func (noopDispatcher) SetPointerButton(context.Context, int32, bool) error { return nil }

// SetKey discards key transitions without allocating.
func (noopDispatcher) SetKey(context.Context, int32, bool) error { return nil }

// TestVirtualDisplayHotPathScaling verifies that VirtualDisplaySource frame
// push/read and VirtualInputSink dispatch scale linearly with call count
// (flat per-call allocations between n and 10n calls).
func TestVirtualDisplayHotPathScaling(t *testing.T) {
	// Measure PushEncodedFrame + ReadFrame allocations at n and 10n.
	ctx := t.Context()
	enc := virtual.SelectEncoder(true, frametrack.Codec_CODEC_H264_AVC, true)
	fmt := &frametrack.PictureFormat{
		Codec:              frametrack.Codec_CODEC_H264_AVC,
		Width:              2560,
		Height:             1440,
		DecoderDescription: []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x01, 0x67, 0x01, 0x00, 0x01, 0x68},
	}
	payload := make([]byte, 16*1024)
	now := time.Now()

	measureFrames := func(count int) float64 {
		src := virtual.NewVirtualDisplaySource(enc, nil)
		defer func() { _ = src.Close() }()
		return testing.AllocsPerRun(5, func() {
			for i := range count {
				src.PushEncodedFrameTimed(fmt, payload, i == 0, now, 1000, 1200)
				if _, _, err := src.ReadFrame(ctx); err != nil {
					t.Fatalf("ReadFrame: %v", err)
				}
			}
		}) / float64(count)
	}

	// Assert per-frame allocations stay flat from n=50 to 10n=500.
	allocsN := measureFrames(50)
	allocs10N := measureFrames(500)
	if allocs10N > allocsN+1 {
		t.Fatalf("VirtualDisplaySource allocs/frame grew from %.2f (n=50) to %.2f (10n=500)", allocsN, allocs10N)
	}

	// Measure VirtualInputSink.Send allocations for pointer moves and FrameAck at n and 10n.
	measureInput := func(count int) float64 {
		sess := virtual.NewInputSession(ctx, 2560, 1440, noopDispatcher{})
		sink := sess.NewInput()
		defer func() { _ = sink.Close() }()
		move := &frametrack.Input{
			Event: &frametrack.Input_Pointer{
				Pointer: &frametrack.PointerInput{X: 0.5, Y: 0.5, Buttons: 0},
			},
		}
		ack := &frametrack.Input{
			Event: &frametrack.Input_Ack{
				Ack: &frametrack.FrameAck{GroupSequence: 1, FrameSequence: 1, ViewerWaitUs: 500},
			},
		}
		return testing.AllocsPerRun(5, func() {
			for i := range count {
				ev := move
				if i%2 == 1 {
					ev = ack
				}
				if err := sink.Send(ctx, ev); err != nil {
					t.Fatalf("Send: %v", err)
				}
			}
		}) / float64(count)
	}

	// Assert per-input allocations stay flat and bounded from n=100 to 10n=1000.
	inN := measureInput(100)
	in10N := measureInput(1000)
	if in10N > inN+1 {
		t.Fatalf("VirtualInputSink allocs/event grew from %.2f (n=100) to %.2f (10n=1000)", inN, in10N)
	}
}
