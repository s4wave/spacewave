//go:build linux

package v4l2

import (
	"bytes"
	"testing"
)

// TestAVCStreamResumesAtIDR checks AVC framing and recovery across a capture gap.
func TestAVCStreamResumesAtIDR(t *testing.T) {
	// The parameter sets can arrive alone and outlive the mapped driver buffer.
	var stream avcStream
	parameters := []byte{0, 0, 0, 1, 0x67, 66, 0, 31, 0x80, 0, 0, 1, 0x68, 0xc0}
	if payload, desc := stream.accessUnit(parameters, 0, false); payload != nil || desc != nil {
		t.Fatal("parameter sets without a picture yielded a frame")
	}
	clear(parameters)

	// Ignore deltas until an IDR can start a group with its cached SPS and PPS.
	delta := []byte{0, 0, 1, 0x41, 0xe0}
	if payload, _ := stream.accessUnit(delta, 1, false); payload != nil {
		t.Fatal("delta yielded a frame before an IDR")
	}
	key := []byte{0, 0, 0, 1, 0x65, 0xb8, 0x10}
	wantKey := []byte{0, 0, 0, 3, 0x65, 0xb8, 0x10}
	wantDesc := []byte{1, 66, 0, 31, 0xff, 0xe1, 0, 5, 0x67, 66, 0, 31, 0x80, 1, 0, 2, 0x68, 0xc0}
	payload, desc := stream.accessUnit(key, 2, false)
	if !bytes.Equal(payload, wantKey) || !bytes.Equal(desc, wantDesc) {
		t.Fatalf("first IDR yielded payload %x and avcC %x", payload, desc)
	}

	// A contiguous delta joins the group. A driver gap seals the prefix.
	wantDelta := []byte{0, 0, 0, 2, 0x41, 0xe0}
	if payload, desc := stream.accessUnit(delta, 3, false); !bytes.Equal(payload, wantDelta) || desc != nil {
		t.Fatalf("delta yielded payload %x and avcC %x", payload, desc)
	}
	for _, seq := range []uint32{5, 6} {
		if payload, _ := stream.accessUnit(delta, seq, false); payload != nil {
			t.Fatalf("delta %d crossed a capture gap", seq)
		}
	}

	// The next IDR needs a complete description even without repeated headers.
	payload, desc = stream.accessUnit(key, 7, false)
	if !bytes.Equal(payload, wantKey) || !bytes.Equal(desc, wantDesc) {
		t.Fatalf("recovery IDR yielded payload %x and avcC %x", payload, desc)
	}
}

// TestTrimJPEGStripsTrailingPadding checks that V4L2 DMA buffer padding after
// EOI is stripped without cutting inside an APP1 thumbnail or stuffed 0xFF 0x00.
func TestTrimJPEGStripsTrailingPadding(t *testing.T) {
	// Build a minimal JPEG containing an APP1 segment with an embedded EOI,
	// a SOS scan with stuffed 0xFF 0x00 and RST0, and trailing DMA padding.
	jpeg := []byte{
		0xff, 0xd8, // SOI
		0xff, 0xe1, 0x00, 0x06, 0xff, 0xd8, 0xff, 0xd9, // APP1 with embedded EOI
		0xff, 0xda, 0x00, 0x04, 0x01, 0x02, // SOS
		0x12, 0xff, 0x00, 0xff, 0xd0, 0x34, // entropy data + stuffed 0x00 + RST0
		0xff, 0xd9, // real EOI
	}
	padded := append(append([]byte(nil), jpeg...), make([]byte, 1024)...)
	padded[len(padded)-2], padded[len(padded)-1] = 0xff, 0xd9 // stale prior EOI in DMA tail

	// Verify zero-padded DMA tail stops at EOI.
	var scratch []byte
	zeroPadded := append(append([]byte(nil), jpeg...), make([]byte, 32768)...)
	if got := copyTrimmedJPEG(&scratch, zeroPadded); !bytes.Equal(got, jpeg) {
		t.Fatalf("copyTrimmedJPEG(zeroPadded) returned %d bytes, want %d bytes", len(got), len(jpeg))
	}

	// Verify copyTrimmedJPEG stops at the real EOI and drops a non-zero stale DMA tail.
	if got := copyTrimmedJPEG(&scratch, padded); !bytes.Equal(got, jpeg) {
		t.Fatalf("copyTrimmedJPEG returned %d bytes (%x), want %d bytes (%x)", len(got), got, len(jpeg), jpeg)
	}
}
