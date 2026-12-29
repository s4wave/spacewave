package vaapiwire

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// TestWireRoundTrip verifies SetDMABUF, Encode, and EncodedFrame binary codecs.
func TestWireRoundTrip(t *testing.T) {
	// Round-trip a multi-plane SetDMABUFMsg.
	dmabuf := SetDMABUFMsg{
		NumPlanes:     2,
		Y0Top:         true,
		Width:         2560,
		Height:        1440,
		FourCC:        0x34325258,
		BackingWidth:  2560,
		BackingHeight: 1440,
		Modifier:      0x0200000000000001,
		Offsets:       [4]uint32{0, 14745600, 0, 0},
		Strides:       [4]uint32{10240, 10240, 0, 0},
	}
	raw := dmabuf.Marshal()
	gotDMABUF, err := UnmarshalSetDMABUF(raw[:])
	if err != nil || gotDMABUF != dmabuf {
		t.Fatalf("SetDMABUF round-trip mismatch: got=%+v err=%v", gotDMABUF, err)
	}

	// Round-trip EncodeMsg.
	enc := EncodeMsg{ForceIDR: true, BitrateKbps: 12000, CapturedAtUs: 1700000000123456}
	encRaw := enc.Marshal()
	gotEnc, err := UnmarshalEncode(encRaw[:])
	if err != nil || gotEnc != enc {
		t.Fatalf("EncodeMsg round-trip mismatch: got=%+v err=%v", gotEnc, err)
	}

	// Round-trip EncodedFrame through a byte buffer.
	want := &EncodedFrame{
		Keyframe:     true,
		Width:        2560,
		Height:       1440,
		CapturedAtUs: 1700000000123456,
		EncodedAtUs:  1700000000125956,
		AVCCDesc:     []byte{1, 0x64, 0x00, 0x32, 0xff, 0xe1, 0, 4, 0x67, 0x64, 0, 0x32, 1, 0, 2, 0x68, 0xee},
		Payload:      []byte{0, 0, 0, 3, 0x65, 0x88, 0x84},
	}
	var buf bytes.Buffer
	if err := WriteEncodedFrame(&buf, want); err != nil {
		t.Fatalf("WriteEncodedFrame: %v", err)
	}
	got, err := ReadEncodedFrame(&buf)
	if err != nil {
		t.Fatalf("ReadEncodedFrame: %v", err)
	}
	if !got.Keyframe || got.Width != want.Width || got.Height != want.Height ||
		got.CapturedAtUs != want.CapturedAtUs || got.EncodedAtUs != want.EncodedAtUs ||
		!bytes.Equal(got.AVCCDesc, want.AVCCDesc) || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("EncodedFrame mismatch: got=%+v want=%+v", got, want)
	}
}

// TestAnnexBConverter verifies SPS/PPS extraction, avcC generation, and
// 4-byte length-prefixed AVCC conversion across keyframes and deltas.
func TestAnnexBConverter(t *testing.T) {
	// Convert an IDR packet containing SPS, PPS, AUD, and IDR NALs.
	var conv AnnexBConverter
	idrPacket := []byte{
		0, 0, 0, 1, 0x09, 0x10, // AUD (dropped)
		0, 0, 0, 1, 0x67, 0x64, 0x00, 0x32, // SPS
		0, 0, 1, 0x68, 0xee, 0x3c, // PPS
		0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21, // IDR
	}
	payload, avcC, isKey := conv.Convert(idrPacket)
	if !isKey || len(avcC) < 11 {
		t.Fatalf("expected keyframe with avcC, got key=%v avcCLen=%d", isKey, len(avcC))
	}
	if len(payload) != 8 || binary.BigEndian.Uint32(payload[:4]) != 4 || payload[4] != 0x65 {
		t.Fatalf("unexpected IDR AVCC payload: %x", payload)
	}

	// Convert a follow-up P-frame and verify avcC is omitted on deltas.
	deltaPacket := []byte{0, 0, 0, 1, 0x41, 0x9a, 0x22}
	deltaPayload, deltaAVCC, deltaKey := conv.Convert(deltaPacket)
	if deltaKey || len(deltaAVCC) != 0 {
		t.Fatalf("expected delta without avcC, got key=%v avcCLen=%d", deltaKey, len(deltaAVCC))
	}
	if len(deltaPayload) != 7 || binary.BigEndian.Uint32(deltaPayload[:4]) != 3 || deltaPayload[4] != 0x41 {
		t.Fatalf("unexpected delta AVCC payload: %x", deltaPayload)
	}
}
