package guest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/iotest"

	"github.com/s4wave/spacewave/media/display/vaapiwire"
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

// TestStreamAnnexBAsAVCCMultiSlice verifies that multi-threaded sliced x264
// output (multiple slice NALs per picture where continuation slices have
// first_mb_in_slice > 0) is grouped into one AVCC Access Unit per picture.
func TestStreamAnnexBAsAVCCMultiSlice(t *testing.T) {
	// Assemble SPS/PPS + 2-slice IDR + 2-slice P-frame.
	sps := []byte{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01}
	pps := []byte{0x68, 0xce, 0x38, 0x80}
	idrSlice0 := []byte{0x65, 0x88, 0x84, 0x00} // leading bit 1 -> first_mb_in_slice = 0
	idrSlice1 := []byte{0x65, 0x02, 0x11, 0x22} // leading bit 0 -> continuation slice
	pSlice0 := []byte{0x41, 0x9a, 0x24}         // leading bit 1 -> first_mb_in_slice = 0
	pSlice1 := []byte{0x41, 0x04, 0x55}         // leading bit 0 -> continuation slice

	var raw bytes.Buffer
	for _, nal := range [][]byte{sps, pps, idrSlice0, idrSlice1, pSlice0, pSlice1} {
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
		t.Fatalf("got %d frames, want 2 (1 multi-slice IDR + 1 multi-slice P)", len(frames))
	}
	wantIDRLen := 4 + len(idrSlice0) + 4 + len(idrSlice1)
	if !frames[0].GetKeyframe() || len(frames[0].GetData()) != wantIDRLen {
		t.Fatalf("unexpected multi-slice IDR: key=%v len=%d want=%d", frames[0].GetKeyframe(), len(frames[0].GetData()), wantIDRLen)
	}
	wantPLen := 4 + len(pSlice0) + 4 + len(pSlice1)
	if frames[1].GetKeyframe() || len(frames[1].GetData()) != wantPLen {
		t.Fatalf("unexpected multi-slice P: key=%v len=%d want=%d", frames[1].GetKeyframe(), len(frames[1].GetData()), wantPLen)
	}
}

// TestStreamFramedAVCC verifies zero-timer vaapiwire-framed AVCC emission
// preserves keyframe flags, avcC descriptions, and capture/encode timestamps.
func TestStreamFramedAVCC(t *testing.T) {
	// Write one keyframe and one delta into a framed vaapiwire byte buffer.
	var buf bytes.Buffer
	if err := vaapiwire.WriteEncodedFrame(&buf, &vaapiwire.EncodedFrame{
		Keyframe:     true,
		Width:        1920,
		Height:       1080,
		CapturedAtUs: 1700000000100000,
		EncodedAtUs:  1700000000103200,
		AVCCDesc:     []byte{1, 0x64, 0, 0x28, 0xff, 0xe1, 0, 4, 0x67, 0x64, 0, 0x28, 1, 0, 2, 0x68, 0xee},
		Payload:      []byte{0, 0, 0, 3, 0x65, 0x88, 0x84},
	}); err != nil {
		t.Fatalf("WriteEncodedFrame(IDR): %v", err)
	}
	if err := vaapiwire.WriteEncodedFrame(&buf, &vaapiwire.EncodedFrame{
		Keyframe:     false,
		Width:        1920,
		Height:       1080,
		CapturedAtUs: 1700000000116000,
		EncodedAtUs:  1700000000118500,
		Payload:      []byte{0, 0, 0, 3, 0x41, 0x9a, 0x22},
	}); err != nil {
		t.Fatalf("WriteEncodedFrame(P): %v", err)
	}

	// Stream both framed packets and check preserved metadata and timestamps.
	var frames []*guestbridge.DisplayFrame
	if err := streamFramedAVCC(&buf, 1280, 720, func(f *guestbridge.DisplayFrame) error {
		frames = append(frames, f)
		return nil
	}); err != nil {
		t.Fatalf("streamFramedAVCC: %v", err)
	}
	if len(frames) != 2 {
		t.Fatalf("got %d frames, want 2", len(frames))
	}
	if !frames[0].GetKeyframe() || frames[0].GetCapturedAtUs() != 1700000000100000 || frames[0].GetEncodedAtUs() != 1700000000103200 {
		t.Fatalf("unexpected IDR frame: %+v", frames[0])
	}
	if frames[1].GetKeyframe() || frames[1].GetEncodedAtUs()-frames[1].GetCapturedAtUs() != 2500 {
		t.Fatalf("unexpected delta frame: %+v", frames[1])
	}
}

// TestStreamAnnexBAsAVCCSplitsAtAnyReadBoundary requires the same frames
// whatever the size of the reads that carry the stream.
func TestStreamAnnexBAsAVCCSplitsAtAnyReadBoundary(t *testing.T) {
	// Assemble a stream that mixes both start code lengths and zero runs.
	var raw bytes.Buffer
	raw.Write([]byte{0xff, 0x00, 0x00})
	for i, nal := range [][]byte{
		{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01},
		{0x68, 0xce, 0x38, 0x80},
		{0x65, 0x88, 0x00, 0x00, 0x02, 0x10},
		{0x41, 0x9a, 0x24, 0x6c},
		{0x41, 0x9b, 0x00, 0x00, 0x03},
	} {
		raw.Write([]byte{0x00, 0x00, 0x00, 0x01}[i%2:])
		raw.Write(nal)
	}

	// Read the stream whole and one byte at a time.
	read := func(r io.Reader) [][]byte {
		var frames [][]byte
		if err := streamAnnexBAsAVCC(t.Context(), r, 64, 64, func(f *guestbridge.DisplayFrame) error {
			frames = append(frames, f.GetData())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return frames
	}
	whole := read(bytes.NewReader(raw.Bytes()))
	split := read(iotest.OneByteReader(bytes.NewReader(raw.Bytes())))

	// Require the three pictures with identical bytes from both reads.
	if len(whole) != 3 || !slices.EqualFunc(whole, split, bytes.Equal) {
		t.Fatalf("whole read frames %x\nsplit read frames %x", whole, split)
	}
}

// BenchmarkStreamAnnexBAsAVCC converts one keyframe NAL of n bytes.
func BenchmarkStreamAnnexBAsAVCC(b *testing.B) {
	for _, n := range []int{400_000, 4_000_000} {
		// Assemble the parameter sets and one large slice without start codes.
		var raw bytes.Buffer
		for _, nal := range [][]byte{
			{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01},
			{0x68, 0xce, 0x38, 0x80},
			bytes.Repeat([]byte{0x65}, n),
		} {
			raw.Write([]byte{0x00, 0x00, 0x00, 0x01})
			raw.Write(nal)
		}

		// Convert the stream once per iteration.
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				if err := streamAnnexBAsAVCC(b.Context(), bytes.NewReader(raw.Bytes()), 64, 64, func(*guestbridge.DisplayFrame) error {
					return nil
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
