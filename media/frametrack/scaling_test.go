package frametrack

import (
	"testing"

	"github.com/s4wave/spacewave/media/track"
)

// TestPicturesHotPathScaling verifies that Pictures.Packet keeps per-frame
// allocations flat between n and 10n delta frames within an open group.
func TestPicturesHotPathScaling(t *testing.T) {
	// Prepare one valid H.264 group header and one delta packet.
	fmtBytes, err := (&PictureFormat{
		Codec:              Codec_CODEC_H264_AVC,
		Width:              2560,
		Height:             1440,
		DecoderDescription: []byte{1, 0x42, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x01, 0x67, 0x01, 0x00, 0x01, 0x68},
	}).MarshalVT()
	if err != nil {
		t.Fatalf("MarshalVT: %v", err)
	}
	keyPkt := &track.Packet{
		Header: &track.GroupHeader{GroupSequence: 1, Format: fmtBytes},
		Frame:  &track.Frame{Keyframe: true, Data: []byte{0, 0, 0, 1, 0x65}},
	}
	deltaPkt := &track.Packet{
		Frame: &track.Frame{Keyframe: false, Data: []byte{0, 0, 0, 1, 0x41}},
	}

	// Measure per-delta allocations at n=100 and 10n=1000.
	measure := func(count int) float64 {
		var pics Pictures
		if pics.Packet(keyPkt) == nil {
			t.Fatal("keyframe packet rejected")
		}
		return testing.AllocsPerRun(10, func() {
			for range count {
				if pics.Packet(deltaPkt) == nil {
					t.Fatal("delta packet rejected")
				}
			}
		}) / float64(count)
	}

	// Verify monotonic FrameSequence across keyframes and deltas.
	var seqPics Pictures
	p1 := seqPics.Packet(keyPkt)
	p2 := seqPics.Packet(deltaPkt)
	p3 := seqPics.Packet(keyPkt)
	if p1.GetFrameSequence() != 1 || p2.GetFrameSequence() != 2 || p3.GetFrameSequence() != 3 {
		t.Fatalf("FrameSequence = [%d, %d, %d], want [1, 2, 3]", p1.GetFrameSequence(), p2.GetFrameSequence(), p3.GetFrameSequence())
	}

	// Assert flat per-frame allocations between n and 10n.
	allocsN := measure(100)
	allocs10N := measure(1000)
	if allocs10N > allocsN+1 {
		t.Fatalf("Pictures.Packet allocs/frame grew from %.2f (n=100) to %.2f (10n=1000)", allocsN, allocs10N)
	}
}
