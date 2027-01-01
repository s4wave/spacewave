package virtual

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/media/frametrack"
)

// TestVirtualDisplaySourceKeepsFramesDecodable pushes frames faster than they
// are read. Each frame that is read decodes from the ones read before it, and
// every other frame is counted as dropped.
func TestVirtualDisplaySourceKeepsFramesDecodable(t *testing.T) {
	// Have the encoder answer each request with its next frame.
	wanted := false
	requests := 0
	source := NewVirtualDisplaySource(
		EncoderSelection{Codec: frametrack.Codec_CODEC_H264_AVC},
		func() { wanted, requests = true, requests+1 },
	)
	format := &frametrack.PictureFormat{Codec: frametrack.Codec_CODEC_H264_AVC}

	// Reuse one buffer for every frame, and skip each read whose number is a
	// multiple of five or seven.
	buf := make([]byte, 1)
	const count = 200
	reads, last := uint64(0), -1
	for i := range count {
		keyframe := i == 0 || wanted
		wanted = wanted && !keyframe
		buf[0] = byte(i)
		source.PushEncodedFrame(format, buf, keyframe, time.Now())
		if i%5 == 0 || i%7 == 0 || source.latest == nil {
			continue
		}

		// The frame holds what was pushed, although the buffer has changed since.
		buf[0] = 0xff
		_, frame, err := source.ReadFrame(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		index := int(frame.GetData()[0])
		if !frame.GetKeyframe() && index != last+1 {
			t.Fatalf("frame %d was read after frame %d, which it does not decode from", index, last)
		}
		reads, last = reads+1, index
	}

	// Nothing is lost without a count, and the last frames are live.
	pending := uint64(0)
	if source.latest != nil {
		pending = 1
	}
	if got := source.DroppedFrames(); got != count-reads-pending {
		t.Errorf("%d frames are counted as dropped, want %d", got, count-reads-pending)
	}
	if requests == 0 || last < count-5 {
		t.Errorf("the last frame read is %d of %d, after %d keyframe requests", last, count, requests)
	}
}

// TestVirtualDisplaySourceRequestKeepsDeltas has one viewer ask for a keyframe.
// The others get the deltas that the encoder makes until it arrives.
func TestVirtualDisplaySourceRequestKeepsDeltas(t *testing.T) {
	// Open a group for every viewer.
	requests := 0
	source := NewVirtualDisplaySource(
		EncoderSelection{Codec: frametrack.Codec_CODEC_H264_AVC},
		func() { requests++ },
	)
	format := &frametrack.PictureFormat{Codec: frametrack.Codec_CODEC_H264_AVC}
	push := func(keyframe bool) {
		t.Helper()
		if !source.PushEncodedFrame(format, []byte{1}, keyframe, time.Now()) {
			t.Fatalf("a frame was dropped after %d requests", requests)
		}
		if _, _, err := source.ReadFrame(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	push(true)

	// Ask twice while the encoder still makes deltas, and again after the keyframe.
	source.RequestKeyframe()
	push(false)
	source.RequestKeyframe()
	push(false)
	if requests != 1 {
		t.Errorf("the encoder was asked %d times for one keyframe, want 1", requests)
	}
	push(true)
	source.RequestKeyframe()
	if requests != 2 {
		t.Errorf("the encoder was asked %d times for two keyframes, want 2", requests)
	}
	push(false)
}
