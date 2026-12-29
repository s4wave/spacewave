package track

import (
	"bytes"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// frameSplitStream is a stream that records each Write call.
type frameSplitStream struct {
	bytes.Buffer
	calls [][]byte
}

// Write records the call.
func (s *frameSplitStream) Write(p []byte) (int, error) {
	s.calls = append(s.calls, p)
	return s.Buffer.Write(p)
}

// Close does nothing.
func (s *frameSplitStream) Close() error { return nil }

// TestFrameSplitMatchesMarshal checks that a frame's head, data and tail
// concatenate to its MarshalVT encoding, with and without data and fields,
// and guards against future Frame proto fields bypassing AppendSplitVT.
func TestFrameSplitMatchesMarshal(t *testing.T) {
	// Fail immediately if track.proto adds or renames a field on Frame.
	ft := reflect.TypeFor[Frame]()
	gotFields := make([]string, ft.NumField())
	for i := range ft.NumField() {
		gotFields[i] = ft.Field(i).Name
	}
	wantFields := []string{"unknownFields", "CapturedAt", "Keyframe", "Data", "FrameIndex", "CapturedAtUs", "EncodedAtUs"}
	if !slices.Equal(gotFields, wantFields) {
		t.Fatalf("Frame fields changed to %v (want %v); update AppendSplitVT", gotFields, wantFields)
	}

	// Build frames that set every field, negative timestamps, unknown fields, only data, empty, and nil.
	data := bytes.Repeat([]byte{0xAB}, 300)
	frames := []*Frame{
		{CapturedAt: timestamppb.New(time.Unix(1700000000, 5)), Keyframe: true, Data: data, FrameIndex: 7, CapturedAtUs: 1700000000000005, EncodedAtUs: 1700000000000100},
		{Data: data, CapturedAtUs: -5, EncodedAtUs: -10, unknownFields: []byte{0x38, 0x01}},
		{Data: data},
		{Keyframe: true, FrameIndex: 3},
		{},
		nil,
	}

	// Compare the split pieces with the generated encoding.
	for i, frame := range frames {
		want, err := frame.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		out, headLen, err := frame.AppendSplitVT([]byte("prefix"))
		if err != nil {
			t.Fatal(err)
		}
		out = out[len("prefix"):]
		got := append(append(append([]byte(nil), out[:headLen]...), frame.PayloadVT()...), out[headLen:]...)
		if !bytes.Equal(got, want) {
			t.Fatalf("frame %d: split encoding differs from MarshalVT", i)
		}
		if len(out) != frame.SizeVT()-len(frame.PayloadVT()) {
			t.Fatalf("frame %d: split appended %d bytes, want SizeVT minus payload", i, len(out))
		}
	}
}

// TestFramePacketSessionSendsDataUncopied checks that a large frame goes through
// a packet session with its data written from the frame's own slice, and decodes.
func TestFramePacketSessionSendsDataUncopied(t *testing.T) {
	// Send a frame whose data is large enough to take the uncopied path.
	frame := &Frame{Keyframe: true, Data: bytes.Repeat([]byte{0x5A}, 256<<10), FrameIndex: 42, CapturedAtUs: 99}
	stream := &frameSplitStream{}
	sess := stream_packet.NewSession(stream, 1<<20)
	if err := sess.SendMsg(frame); err != nil {
		t.Fatal(err)
	}

	// The data reached the stream as the frame's own slice.
	var aliased bool
	for _, call := range stream.calls {
		if len(call) == len(frame.Data) && &call[0] == &frame.Data[0] {
			aliased = true
		}
	}
	if !aliased {
		t.Fatalf("frame data was copied: %d writes, none aliasing the frame", len(stream.calls))
	}

	// The receiver decodes the same frame.
	got := &Frame{}
	if err := sess.RecvMsg(got); err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(frame) {
		t.Fatal("decoded frame differs")
	}
}
