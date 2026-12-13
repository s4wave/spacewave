package guest

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/s4wave/spacewave/os/guestbridge"
)

// TestStreamAnnexBAsAVCC verifies that Annex-B SPS/PPS + IDR + P-frame NALs
// are converted into ISO 14496-15 avcC decoder descriptions and 4-byte
// length-prefixed AVCC access units.
func TestStreamAnnexBAsAVCC(t *testing.T) {
	// Assemble a minimal Annex-B stream: SPS, PPS, IDR keyframe, non-IDR delta.
	sps := []byte{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01}
	pps := []byte{0x68, 0xce, 0x38, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x00, 0x10}
	delta := []byte{0x41, 0x9a, 0x24, 0x6c}

	var raw bytes.Buffer
	for _, nal := range [][]byte{sps, pps, idr, delta} {
		raw.Write([]byte{0x00, 0x00, 0x00, 0x01})
		raw.Write(nal)
	}

	var frames []*guestbridge.DisplayFrame
	if err := streamAnnexBAsAVCC(t.Context(), &raw, 2560, 1440, func(f *guestbridge.DisplayFrame) error {
		frames = append(frames, f)
		return nil
	}); err != nil {
		t.Fatalf("streamAnnexBAsAVCC: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("got %d frames, want 2", len(frames))
	}

	// Verify keyframe carries avcC description and 4-byte length-prefixed IDR NAL.
	kf := frames[0]
	if !kf.GetKeyframe() || kf.GetCodec() != "h264" || kf.GetWidth() != 2560 || kf.GetHeight() != 1440 {
		t.Fatalf("unexpected keyframe metadata: %+v", kf)
	}
	desc := kf.GetDecoderDescription()
	if len(desc) < 7 || desc[0] != 1 || desc[1] != 0x42 || desc[2] != 0xe0 || desc[3] != 0x1f {
		t.Fatalf("invalid avcC description: %x", desc)
	}
	if gotLen := binary.BigEndian.Uint32(kf.GetData()[:4]); int(gotLen) != len(idr) {
		t.Fatalf("keyframe AVCC NAL len = %d, want %d", gotLen, len(idr))
	}

	// Verify delta frame is marked non-keyframe without repeating avcC.
	df := frames[1]
	if df.GetKeyframe() || len(df.GetDecoderDescription()) != 0 {
		t.Fatalf("unexpected delta frame: keyframe=%v descLen=%d", df.GetKeyframe(), len(df.GetDecoderDescription()))
	}
	if gotLen := binary.BigEndian.Uint32(df.GetData()[:4]); int(gotLen) != len(delta) {
		t.Fatalf("delta AVCC NAL len = %d, want %d", gotLen, len(delta))
	}
}
